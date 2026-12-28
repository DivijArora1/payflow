package bookingservice

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"payflow/internal/booking"
	"payflow/internal/bookingstore"
	"payflow/internal/payflowclient"
)

// ---------- test helpers: fakes that replace the database and PayFlow ----------

// fakeStore keeps flights and bookings in memory and follows the same rules
// as the real store (seat holding, payment attaching).
type fakeStore struct {
	flights   map[string]*booking.Flight
	bookings  map[string]*booking.Booking
	attachErr error // if set, AttachPayment fails with this
}

func newFakeStore(flights ...*booking.Flight) *fakeStore {
	fs := &fakeStore{flights: map[string]*booking.Flight{}, bookings: map[string]*booking.Booking{}}
	for _, f := range flights {
		cp := *f
		fs.flights[f.ID] = &cp
	}
	return fs
}

func (f *fakeStore) ListFlights(_ context.Context) ([]booking.Flight, error) {
	var out []booking.Flight
	for _, fl := range f.flights {
		out = append(out, *fl)
	}
	return out, nil
}

func (f *fakeStore) GetFlight(_ context.Context, id string) (*booking.Flight, error) {
	fl, ok := f.flights[id]
	if !ok {
		return nil, bookingstore.ErrFlightNotFound
	}
	cp := *fl
	return &cp, nil
}

func (f *fakeStore) CreateBooking(_ context.Context, b *booking.Booking) error {
	fl, ok := f.flights[b.FlightID]
	if !ok {
		return bookingstore.ErrFlightNotFound
	}
	if fl.SeatsAvailable < b.Seats {
		return bookingstore.ErrNotEnoughSeats
	}
	fl.SeatsAvailable -= b.Seats
	b.Status = booking.StatusPendingPayment
	cp := *b
	f.bookings[b.ID] = &cp
	return nil
}

func (f *fakeStore) GetBooking(_ context.Context, id string) (*booking.Booking, error) {
	b, ok := f.bookings[id]
	if !ok {
		return nil, bookingstore.ErrNotFound
	}
	cp := *b
	return &cp, nil
}

func (f *fakeStore) AttachPayment(_ context.Context, bookingID, paymentID, gatewayOrderID string) (*booking.Booking, error) {
	if f.attachErr != nil {
		return nil, f.attachErr
	}
	b, ok := f.bookings[bookingID]
	if !ok {
		return nil, bookingstore.ErrNotFound
	}
	if b.Status != booking.StatusPendingPayment {
		return nil, fmt.Errorf("%w: booking is %s", booking.ErrNotPayable, b.Status)
	}
	b.PaymentID, b.GatewayOrderID = paymentID, gatewayOrderID
	cp := *b
	return &cp, nil
}

// fakePayFlow records how it was called and can be told to fail.
type fakePayFlow struct {
	calls   int
	lastReq payflowclient.CreatePaymentRequest
	lastKey string
	err     error
}

func (p *fakePayFlow) CreatePayment(_ context.Context, req payflowclient.CreatePaymentRequest, key string) (*payflowclient.Payment, error) {
	p.calls++
	p.lastReq, p.lastKey = req, key
	if p.err != nil {
		return nil, p.err
	}
	return &payflowclient.Payment{
		ID:             "pay_1",
		ReferenceID:    req.ReferenceID,
		Amount:         req.Amount,
		Currency:       req.Currency,
		Status:         "PENDING",
		GatewayOrderID: "order_1",
	}, nil
}

const callbackURL = "http://localhost:8081/webhooks/payment"

// t0 is the pretend "now" for every test.
var t0 = time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)

func testFlight() *booking.Flight {
	return &booking.Flight{
		ID: "PF-101", Origin: "DEL", Destination: "BOM",
		DepartureTime: time.Date(2027, 1, 15, 3, 0, 0, 0, time.UTC),
		Price:         450000, SeatsTotal: 20, SeatsAvailable: 20,
	}
}

func newTestService() (*Service, *fakeStore, *fakePayFlow) {
	fs := newFakeStore(testFlight())
	pf := &fakePayFlow{}
	svc := New(fs, pf, callbackURL)
	svc.now = func() time.Time { return t0 }
	return svc, fs, pf
}

func validInput() CreateBookingInput {
	return CreateBookingInput{
		FlightID: "PF-101", PassengerName: "Rahul Sharma", PassengerEmail: "rahul@example.com", Seats: 2,
	}
}

// ---------- CreateBooking ----------

func TestCreateBookingHappyPath(t *testing.T) {
	svc, fs, _ := newTestService()

	b, err := svc.CreateBooking(context.Background(), validInput())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.HasPrefix(b.ID, "bk_") || b.Status != booking.StatusPendingPayment {
		t.Errorf("unexpected booking: %+v", b)
	}
	// The server worked out the price: 2 seats x 450000 paise.
	if b.Amount != 900000 {
		t.Errorf("expected amount 900000, got %d", b.Amount)
	}
	if !b.ExpiresAt.Equal(t0.Add(HoldDuration)) {
		t.Errorf("expected expiry %v, got %v", t0.Add(HoldDuration), b.ExpiresAt)
	}
	if left := fs.flights["PF-101"].SeatsAvailable; left != 18 {
		t.Errorf("expected 18 seats left, got %d", left)
	}
	if fs.bookings[b.ID] == nil {
		t.Errorf("booking was not saved")
	}
}

func TestCreateBookingTidiesInput(t *testing.T) {
	svc, _, _ := newTestService()
	in := validInput()
	in.FlightID = "  PF-101 "
	in.PassengerName = "  Rahul Sharma  "
	in.PassengerEmail = " rahul@example.com "

	b, err := svc.CreateBooking(context.Background(), in)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if b.FlightID != "PF-101" || b.PassengerName != "Rahul Sharma" || b.PassengerEmail != "rahul@example.com" {
		t.Errorf("input was not tidied: %+v", b)
	}
}

func TestCreateBookingRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*CreateBookingInput)
	}{
		{"missing flight", func(in *CreateBookingInput) { in.FlightID = "  " }},
		{"missing name", func(in *CreateBookingInput) { in.PassengerName = "" }},
		{"name too long", func(in *CreateBookingInput) { in.PassengerName = strings.Repeat("a", 101) }},
		{"email without @", func(in *CreateBookingInput) { in.PassengerEmail = "not-an-email" }},
		{"email with display name", func(in *CreateBookingInput) { in.PassengerEmail = "Rahul <rahul@example.com>" }},
		{"zero seats", func(in *CreateBookingInput) { in.Seats = 0 }},
		{"too many seats", func(in *CreateBookingInput) { in.Seats = MaxSeatsPerBooking + 1 }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, fs, _ := newTestService()
			in := validInput()
			tt.mutate(&in)

			_, err := svc.CreateBooking(context.Background(), in)
			if !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("expected ErrInvalidInput, got %v", err)
			}
			if len(fs.bookings) != 0 || fs.flights["PF-101"].SeatsAvailable != 20 {
				t.Errorf("nothing may be saved or held for invalid input")
			}
		})
	}
}

func TestCreateBookingUnknownFlight(t *testing.T) {
	svc, _, _ := newTestService()
	in := validInput()
	in.FlightID = "PF-999"

	_, err := svc.CreateBooking(context.Background(), in)
	if !errors.Is(err, ErrFlightNotFound) {
		t.Fatalf("expected ErrFlightNotFound, got %v", err)
	}
}

func TestCreateBookingSoldOut(t *testing.T) {
	svc, fs, _ := newTestService()
	fs.flights["PF-101"].SeatsAvailable = 1

	_, err := svc.CreateBooking(context.Background(), validInput()) // asks for 2
	if !errors.Is(err, ErrNotEnoughSeats) {
		t.Fatalf("expected ErrNotEnoughSeats, got %v", err)
	}
	if len(fs.bookings) != 0 {
		t.Errorf("no booking may be saved")
	}
}

func TestCreateBookingRefusesFlightThatAlreadyLeft(t *testing.T) {
	svc, fs, _ := newTestService()
	fs.flights["PF-101"].DepartureTime = t0.Add(-time.Hour)

	_, err := svc.CreateBooking(context.Background(), validInput())
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput, got %v", err)
	}
	if fs.flights["PF-101"].SeatsAvailable != 20 {
		t.Errorf("no seats may be held")
	}
}

// ---------- PayForBooking ----------

func newBooking(t *testing.T, svc *Service) *booking.Booking {
	t.Helper()
	b, err := svc.CreateBooking(context.Background(), validInput())
	if err != nil {
		t.Fatalf("create booking: %v", err)
	}
	return b
}

func TestPayForBookingHappyPath(t *testing.T) {
	svc, fs, pf := newTestService()
	b := newBooking(t, svc)

	got, err := svc.PayForBooking(context.Background(), b.ID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if got.PaymentID != "pay_1" || got.GatewayOrderID != "order_1" || got.Status != booking.StatusPendingPayment {
		t.Errorf("unexpected booking: %+v", got)
	}
	if fs.bookings[b.ID].PaymentID != "pay_1" {
		t.Errorf("the payment was not saved on the booking")
	}

	// PayFlow must have been asked for the SERVER's amount, with our booking ID as the reference.
	want := payflowclient.CreatePaymentRequest{
		Amount: 900000, Currency: "INR", ReferenceID: b.ID, CallbackURL: callbackURL,
	}
	if pf.calls != 1 || pf.lastReq != want {
		t.Errorf("PayFlow got %d calls, request %+v, want %+v", pf.calls, pf.lastReq, want)
	}
	if pf.lastKey != b.ID {
		t.Errorf("idempotency key should be the booking ID, got %q", pf.lastKey)
	}
}

func TestPayForBookingTwiceStartsOnlyOnePayment(t *testing.T) {
	svc, _, pf := newTestService()
	b := newBooking(t, svc)

	first, err := svc.PayForBooking(context.Background(), b.ID)
	if err != nil {
		t.Fatalf("first call: %v", err)
	}
	second, err := svc.PayForBooking(context.Background(), b.ID)
	if err != nil {
		t.Fatalf("second call: %v", err)
	}

	if first.PaymentID != second.PaymentID || second.PaymentID != "pay_1" {
		t.Errorf("both calls must return the same payment: %q and %q", first.PaymentID, second.PaymentID)
	}
	if pf.calls != 1 {
		t.Errorf("PayFlow must be called once, got %d calls", pf.calls)
	}
}

func TestPayForBookingUnknownBooking(t *testing.T) {
	svc, _, pf := newTestService()

	_, err := svc.PayForBooking(context.Background(), "bk_nope")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if pf.calls != 0 {
		t.Errorf("PayFlow must not be called")
	}
}

func TestPayForBookingAfterItExpired(t *testing.T) {
	svc, _, pf := newTestService()
	b := newBooking(t, svc)

	// 16 minutes later: the hold is over, even though the background job has not run yet.
	svc.now = func() time.Time { return t0.Add(16 * time.Minute) }

	_, err := svc.PayForBooking(context.Background(), b.ID)
	if !errors.Is(err, ErrBookingExpired) {
		t.Fatalf("expected ErrBookingExpired, got %v", err)
	}
	if pf.calls != 0 {
		t.Errorf("PayFlow must not be called for an expired booking")
	}
}

func TestPayForBookingThatIsNotWaitingForPayment(t *testing.T) {
	for _, status := range []booking.Status{
		booking.StatusConfirmed, booking.StatusFailed, booking.StatusExpired, booking.StatusCancelled,
	} {
		t.Run(string(status), func(t *testing.T) {
			svc, fs, pf := newTestService()
			b := newBooking(t, svc)
			fs.bookings[b.ID].Status = status

			_, err := svc.PayForBooking(context.Background(), b.ID)
			if !errors.Is(err, ErrNotPayable) {
				t.Fatalf("expected ErrNotPayable, got %v", err)
			}
			if pf.calls != 0 {
				t.Errorf("PayFlow must not be called")
			}
		})
	}
}

func TestPayForBookingWhenPayFlowIsUnavailable(t *testing.T) {
	svc, fs, pf := newTestService()
	pf.err = fmt.Errorf("%w: connection refused", payflowclient.ErrUnavailable)
	b := newBooking(t, svc)

	_, err := svc.PayForBooking(context.Background(), b.ID)
	if !errors.Is(err, ErrPaymentUnavailable) {
		t.Fatalf("expected ErrPaymentUnavailable, got %v", err)
	}
	// The booking is untouched, so the customer can simply try again.
	if got := fs.bookings[b.ID]; got.PaymentID != "" || got.Status != booking.StatusPendingPayment {
		t.Errorf("booking must be unchanged: %+v", got)
	}
}

func TestPayForBookingWhenPayFlowRejectsTheRequest(t *testing.T) {
	svc, _, pf := newTestService()
	pf.err = fmt.Errorf("%w: amount must be greater than 0", payflowclient.ErrRejected)
	b := newBooking(t, svc)

	_, err := svc.PayForBooking(context.Background(), b.ID)
	if err == nil {
		t.Fatal("expected an error")
	}
	// A rejection is our bug, not "PayFlow is down", so it must not look like an outage.
	if errors.Is(err, ErrPaymentUnavailable) {
		t.Errorf("a rejection must not be reported as unavailable: %v", err)
	}
	if !errors.Is(err, payflowclient.ErrRejected) {
		t.Errorf("the original error should still be inside: %v", err)
	}
}

func TestPayForBookingWhenTheBookingEndsMeanwhile(t *testing.T) {
	svc, fs, _ := newTestService()
	b := newBooking(t, svc)
	// Between our check and saving the payment, the booking was expired by the background job.
	fs.attachErr = fmt.Errorf("%w: booking is EXPIRED", booking.ErrNotPayable)

	_, err := svc.PayForBooking(context.Background(), b.ID)
	if !errors.Is(err, ErrNotPayable) {
		t.Fatalf("expected ErrNotPayable, got %v", err)
	}
}

// ---------- lookups ----------

func TestGetBookingAndListFlights(t *testing.T) {
	svc, _, _ := newTestService()
	b := newBooking(t, svc)

	got, err := svc.GetBooking(context.Background(), b.ID)
	if err != nil || got.ID != b.ID {
		t.Fatalf("get booking: %+v, %v", got, err)
	}
	if _, err := svc.GetBooking(context.Background(), "bk_nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("expected ErrNotFound, got %v", err)
	}

	flights, err := svc.ListFlights(context.Background())
	if err != nil || len(flights) != 1 || flights[0].ID != "PF-101" {
		t.Errorf("list flights: %+v, %v", flights, err)
	}
}
