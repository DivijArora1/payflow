// Package service holds PayFlow's business logic. It connects the store
// (database) and the gateway (Razorpay or the mock). It knows nothing about HTTP.
package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"payflow/internal/gateway"
	"payflow/internal/payment"
	"payflow/internal/store"
)

// Errors the HTTP layer will turn into status codes.
var (
	ErrInvalidInput  = errors.New("invalid input")  // -> 400
	ErrGatewayFailed = errors.New("gateway failed") // -> 502
	ErrNotFound      = store.ErrNotFound            // -> 404
)

// Event types the gateway can report to us.
const (
	EventPaymentCaptured = "payment.captured" // the customer paid
	EventPaymentFailed   = "payment.failed"   // the payment did not go through
)

// Store is the list of database operations the service needs.
// The real *store.Store satisfies it, and so can a fake one in tests.
type Store interface {
	InsertPayment(ctx context.Context, p *payment.Payment) error
	GetPayment(ctx context.Context, id string) (*payment.Payment, error)
	GetPaymentByGatewayOrderID(ctx context.Context, orderID string) (*payment.Payment, error)
	UpdateStatus(ctx context.Context, u store.StatusUpdate) (*payment.Payment, error)
}

// Compile-time check that the real store matches the interface above.
var _ Store = (*store.Store)(nil)

// Service is the business logic object.
type Service struct {
	store   Store
	gateway gateway.Gateway
}

// New builds a Service from a store and a gateway.
func New(s Store, g gateway.Gateway) *Service {
	return &Service{store: s, gateway: g}
}

// CreatePaymentInput is what a caller must provide to start a payment.
type CreatePaymentInput struct {
	Amount      int64  // in paise
	Currency    string // only "INR" for now
	ReferenceID string // the caller's own ID, e.g. a booking_id
	CallbackURL string // optional: where we notify the caller later
}

// CreatePayment validates the input, saves the payment, creates an order at the
// gateway, and moves the payment to PENDING. If the gateway fails, the payment
// is saved as FAILED and an error is returned.
func (s *Service) CreatePayment(ctx context.Context, in CreatePaymentInput) (*payment.Payment, error) {
	if err := validate(in); err != nil {
		return nil, err
	}

	// 1. Save first, so there is always a record of what we attempted.
	p := &payment.Payment{
		ID:          payment.NewID("pay"),
		ReferenceID: in.ReferenceID,
		Amount:      in.Amount,
		Currency:    in.Currency,
		Status:      payment.StatusCreated,
		CallbackURL: in.CallbackURL,
	}
	if err := s.store.InsertPayment(ctx, p); err != nil {
		return nil, fmt.Errorf("save payment: %w", err)
	}

	// 2. Ask the gateway for an order. Our payment ID goes along as the receipt.
	order, gwErr := s.gateway.CreateOrder(ctx, gateway.CreateOrderRequest{
		Amount:   p.Amount,
		Currency: p.Currency,
		Receipt:  p.ID,
	})

	// From here on we record the outcome even if the caller has gone away.
	saveCtx, cancel := detached(ctx)
	defer cancel()

	// 3a. Gateway failed: record FAILED in the payment and the ledger.
	if gwErr != nil {
		_, err := s.store.UpdateStatus(saveCtx, store.StatusUpdate{
			PaymentID: p.ID,
			To:        payment.StatusFailed,
			Source:    payment.SourceSystem,
		})
		if err != nil {
			return nil, fmt.Errorf("gateway failed (%v) and marking the payment FAILED also failed: %w", gwErr, err)
		}
		return nil, fmt.Errorf("%w: %w", ErrGatewayFailed, gwErr)
	}

	// 3b. Gateway worked: remember its order ID and move to PENDING.
	pending, err := s.store.UpdateStatus(saveCtx, store.StatusUpdate{
		PaymentID:      p.ID,
		To:             payment.StatusPending,
		Source:         payment.SourceAPI,
		GatewayOrderID: order.OrderID,
	})
	if err != nil {
		return nil, fmt.Errorf("mark payment PENDING: %w", err)
	}
	return pending, nil
}

// GetPayment returns one payment, or ErrNotFound.
func (s *Service) GetPayment(ctx context.Context, id string) (*payment.Payment, error) {
	return s.store.GetPayment(ctx, id)
}

// GatewayEventInput is a payment result reported by the gateway (the webhook).
type GatewayEventInput struct {
	EventID        string // the gateway's unique ID for this event
	Type           string // EventPaymentCaptured or EventPaymentFailed
	GatewayOrderID string // which order the event is about
}

// HandleGatewayEvent applies a gateway result to the matching payment:
// "captured" moves PENDING to SUCCESS, "failed" moves PENDING to FAILED.
//
// Gateways can deliver the same event more than once, so an event that
// describes the state the payment is already in is accepted and ignored.
func (s *Service) HandleGatewayEvent(ctx context.Context, in GatewayEventInput) (*payment.Payment, error) {
	target, err := statusForEvent(in)
	if err != nil {
		return nil, err
	}

	// A webhook knows the gateway's order ID, not our payment ID.
	p, err := s.store.GetPaymentByGatewayOrderID(ctx, in.GatewayOrderID)
	if err != nil {
		return nil, err
	}

	// Already in the state this event describes: nothing to do.
	if p.Status == target {
		return p, nil
	}

	// Record the result even if the gateway hangs up on us.
	saveCtx, cancel := detached(ctx)
	defer cancel()

	updated, err := s.store.UpdateStatus(saveCtx, store.StatusUpdate{
		PaymentID:      p.ID,
		To:             target,
		Source:         payment.SourceWebhook,
		GatewayEventID: in.EventID,
	})
	if err != nil {
		// Two copies of the same event can arrive at the same moment. The loser
		// is refused by the state machine, but the payment is already where the
		// event wanted it, so that is not an error.
		if errors.Is(err, payment.ErrInvalidTransition) {
			current, getErr := s.store.GetPayment(saveCtx, p.ID)
			if getErr == nil && current.Status == target {
				return current, nil
			}
		}
		return nil, err
	}
	return updated, nil
}

// statusForEvent checks a gateway event and returns the status it asks for.
func statusForEvent(in GatewayEventInput) (payment.Status, error) {
	if strings.TrimSpace(in.EventID) == "" {
		return "", fmt.Errorf("%w: event_id is required", ErrInvalidInput)
	}
	if strings.TrimSpace(in.GatewayOrderID) == "" {
		return "", fmt.Errorf("%w: gateway_order_id is required", ErrInvalidInput)
	}

	switch in.Type {
	case EventPaymentCaptured:
		return payment.StatusSuccess, nil
	case EventPaymentFailed:
		return payment.StatusFailed, nil
	default:
		return "", fmt.Errorf("%w: unsupported event type %q", ErrInvalidInput, in.Type)
	}
}

// validate checks the input before anything is saved.
func validate(in CreatePaymentInput) error {
	if in.Amount <= 0 {
		return fmt.Errorf("%w: amount must be greater than 0", ErrInvalidInput)
	}
	if in.Currency != "INR" {
		return fmt.Errorf("%w: only INR is supported", ErrInvalidInput)
	}
	if strings.TrimSpace(in.ReferenceID) == "" {
		return fmt.Errorf("%w: reference_id is required", ErrInvalidInput)
	}
	if in.CallbackURL != "" {
		u, err := url.Parse(in.CallbackURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("%w: callback_url must be a valid http or https URL", ErrInvalidInput)
		}
	}
	return nil
}

// detached returns a context that is NOT cancelled when ctx is cancelled
// (for example when the client hangs up), but has its own 5 second limit.
// Used so we never lose the record of what the gateway did.
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}
