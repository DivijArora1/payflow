// Package bookingservice holds the business logic of the mock booking app.
// It connects the booking database and PayFlow. It knows nothing about HTTP requests.
package bookingservice

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"payflow/internal/booking"
	"payflow/internal/bookingstore"
	"payflow/internal/payflowclient"
)

const (
	// HoldDuration is how long unpaid seats are held before the booking expires.
	HoldDuration = 15 * time.Minute

	// MaxSeatsPerBooking matches the CHECK rule in the database.
	MaxSeatsPerBooking = 9

	maxNameLength = 100
	currencyINR   = "INR"
)

// Errors the HTTP layer will turn into status codes (Step 9).
var (
	ErrInvalidInput       = errors.New("invalid input")
	ErrNotFound           = bookingstore.ErrNotFound
	ErrFlightNotFound     = bookingstore.ErrFlightNotFound
	ErrNotEnoughSeats     = bookingstore.ErrNotEnoughSeats
	ErrNotPayable         = booking.ErrNotPayable
	ErrBookingExpired     = errors.New("booking has expired")
	ErrPaymentUnavailable = errors.New("payment service unavailable")
)

// Store is the list of database operations the service needs.
// The real *bookingstore.Store satisfies it, and so can a fake in tests.
type Store interface {
	ListFlights(ctx context.Context) ([]booking.Flight, error)
	GetFlight(ctx context.Context, id string) (*booking.Flight, error)
	CreateBooking(ctx context.Context, b *booking.Booking) error
	GetBooking(ctx context.Context, id string) (*booking.Booking, error)
	AttachPayment(ctx context.Context, bookingID, paymentID, gatewayOrderID string) (*booking.Booking, error)
}

// PayFlow is what the service needs from the PayFlow client.
type PayFlow interface {
	CreatePayment(ctx context.Context, req payflowclient.CreatePaymentRequest, idempotencyKey string) (*payflowclient.Payment, error)
}

// Compile-time checks that the real implementations match the interfaces.
var (
	_ Store   = (*bookingstore.Store)(nil)
	_ PayFlow = (*payflowclient.Client)(nil)
)

// Service is the booking business logic.
type Service struct {
	store       Store
	payflow     PayFlow
	callbackURL string           // where PayFlow should report payment results
	now         func() time.Time // replaceable in tests
}

// New builds a Service. callbackURL is the address of this app's
// payment-result endpoint, for example "http://localhost:8081/webhooks/payment".
func New(s Store, p PayFlow, callbackURL string) *Service {
	return &Service{store: s, payflow: p, callbackURL: callbackURL, now: time.Now}
}

// ListFlights returns all flights.
func (s *Service) ListFlights(ctx context.Context) ([]booking.Flight, error) {
	return s.store.ListFlights(ctx)
}

// GetBooking returns one booking, or ErrNotFound.
func (s *Service) GetBooking(ctx context.Context, id string) (*booking.Booking, error) {
	return s.store.GetBooking(ctx, id)
}

// CreateBookingInput is what a customer provides to book seats.
// Note there is no amount: the server works out the price itself.
type CreateBookingInput struct {
	FlightID       string
	PassengerName  string
	PassengerEmail string
	Seats          int
}

// CreateBooking validates the request, works out the price, holds the seats and
// saves a PENDING_PAYMENT booking that expires after HoldDuration.
func (s *Service) CreateBooking(ctx context.Context, in CreateBookingInput) (*booking.Booking, error) {
	in, err := validate(in)
	if err != nil {
		return nil, err
	}

	flight, err := s.store.GetFlight(ctx, in.FlightID)
	if err != nil {
		return nil, err // ErrFlightNotFound or a database error
	}

	now := s.now()
	if !flight.DepartureTime.After(now) {
		return nil, fmt.Errorf("%w: flight %s has already departed", ErrInvalidInput, flight.ID)
	}

	// The price is calculated here, from the flight's price. Never from the caller.
	b := &booking.Booking{
		ID:             booking.NewID("bk"),
		FlightID:       flight.ID,
		PassengerName:  in.PassengerName,
		PassengerEmail: in.PassengerEmail,
		Seats:          in.Seats,
		Amount:         flight.Price * int64(in.Seats),
		ExpiresAt:      now.Add(HoldDuration),
	}

	// Holds the seats and saves the booking in one transaction.
	if err := s.store.CreateBooking(ctx, b); err != nil {
		return nil, err // ErrNotEnoughSeats, ErrFlightNotFound or a database error
	}
	return b, nil
}

// PayForBooking starts the payment for a booking by asking PayFlow to create one.
// On success the booking carries PayFlow's payment ID and the gateway order ID.
//
// Calling it again for a booking that already has a payment simply returns that
// booking, so a double click cannot start two payments.
func (s *Service) PayForBooking(ctx context.Context, bookingID string) (*booking.Booking, error) {
	b, err := s.store.GetBooking(ctx, bookingID)
	if err != nil {
		return nil, err
	}

	if b.Status != booking.StatusPendingPayment {
		return nil, fmt.Errorf("%w: booking is %s", ErrNotPayable, b.Status)
	}
	// The background job that expires bookings runs once a minute, so a booking
	// can be a little overdue and still say PENDING_PAYMENT. Check the clock ourselves.
	if !s.now().Before(b.ExpiresAt) {
		return nil, ErrBookingExpired
	}
	if b.PaymentID != "" {
		return b, nil
	}

	// One payment per booking, so the booking ID doubles as the idempotency key.
	// PayFlow starts honouring it in Week 3, which also closes the small gap where
	// two simultaneous requests could each create a payment.
	p, err := s.payflow.CreatePayment(ctx, payflowclient.CreatePaymentRequest{
		Amount:      b.Amount,
		Currency:    currencyINR,
		ReferenceID: b.ID,
		CallbackURL: s.callbackURL,
	}, b.ID)
	if err != nil {
		if errors.Is(err, payflowclient.ErrUnavailable) {
			return nil, fmt.Errorf("%w: %w", ErrPaymentUnavailable, err)
		}
		// PayFlow understood us and said no: that is a bug on our side, not the customer's.
		return nil, fmt.Errorf("create payment: %w", err)
	}

	// The payment now exists at PayFlow. Record the link even if the customer
	// has already hung up, or we would lose track of it.
	saveCtx, cancel := detached(ctx)
	defer cancel()

	updated, err := s.store.AttachPayment(saveCtx, b.ID, p.ID, p.GatewayOrderID)
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// validate checks and tidies the input.
func validate(in CreateBookingInput) (CreateBookingInput, error) {
	in.FlightID = strings.TrimSpace(in.FlightID)
	in.PassengerName = strings.TrimSpace(in.PassengerName)
	in.PassengerEmail = strings.TrimSpace(in.PassengerEmail)

	if in.FlightID == "" {
		return in, fmt.Errorf("%w: flight_id is required", ErrInvalidInput)
	}
	if in.PassengerName == "" {
		return in, fmt.Errorf("%w: passenger_name is required", ErrInvalidInput)
	}
	if utf8.RuneCountInString(in.PassengerName) > maxNameLength {
		return in, fmt.Errorf("%w: passenger_name must be at most %d characters", ErrInvalidInput, maxNameLength)
	}
	// ParseAddress also accepts "Name <a@b.com>", so insist the plain address is the whole input.
	addr, err := mail.ParseAddress(in.PassengerEmail)
	if err != nil || addr.Address != in.PassengerEmail {
		return in, fmt.Errorf("%w: passenger_email is not a valid email address", ErrInvalidInput)
	}
	if in.Seats < 1 || in.Seats > MaxSeatsPerBooking {
		return in, fmt.Errorf("%w: seats must be between 1 and %d", ErrInvalidInput, MaxSeatsPerBooking)
	}
	return in, nil
}

// detached returns a context that is NOT cancelled when ctx is cancelled
// (for example when the client hangs up), but has its own 5 second limit.
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}
