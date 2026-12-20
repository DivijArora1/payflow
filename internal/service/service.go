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

// Errors the HTTP layer will turn into status codes (Step 5).
var (
	ErrInvalidInput  = errors.New("invalid input")  // -> 400
	ErrGatewayFailed = errors.New("gateway failed") // -> 502
	ErrNotFound      = store.ErrNotFound            // -> 404
)

// Store is the list of database operations the service needs.
// The real *store.Store satisfies it, and so can a fake one in tests.
type Store interface {
	InsertPayment(ctx context.Context, p *payment.Payment) error
	GetPayment(ctx context.Context, id string) (*payment.Payment, error)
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
	//above th gatedway was being mocked and sent usthe orderID back to the service. The service then updates the payment status to PENDING if the gateway call was successful, or to FAILED if it failed.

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
