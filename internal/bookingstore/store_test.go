package bookingstore

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"payflow/internal/booking"
)

// newTestStore connects to the real database. If it cannot connect
// (for example Docker is not running), the test is skipped, not failed.
func newTestStore(t *testing.T) *Store {
	t.Helper()

	url := os.Getenv("DATABASE_URL")
	if url == "" {
		url = "postgres://payflow:payflow@localhost:5435/payflow?sslmode=disable"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Skipf("skipping, cannot create pool: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Skipf("skipping, database not reachable: %v", err)
	}
	t.Cleanup(pool.Close)

	// The database is up, so a missing table is a real problem, not a skip.
	var table *string
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.bookings')::text`).Scan(&table); err != nil || table == nil {
		t.Fatalf("the bookings table does not exist: apply migrations/002_booking.sql first")
	}

	return New(pool)
}

// newTestFlight inserts a private flight for one test and removes it afterwards.
func newTestFlight(t *testing.T, s *Store, seats int) *booking.Flight {
	t.Helper()
	ctx := context.Background()

	f := &booking.Flight{
		ID:             booking.NewID("TST"),
		Origin:         "DEL",
		Destination:    "BOM",
		DepartureTime:  time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second),
		Price:          450000,
		SeatsTotal:     seats,
		SeatsAvailable: seats,
	}

	t.Cleanup(func() {
		_, _ = s.pool.Exec(ctx, `DELETE FROM bookings WHERE flight_id = $1`, f.ID)
		_, _ = s.pool.Exec(ctx, `DELETE FROM flights WHERE id = $1`, f.ID)
	})

	_, err := s.pool.Exec(ctx, `
		INSERT INTO flights (id, origin, destination, departure_time, price, seats_total, seats_available)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		f.ID, f.Origin, f.Destination, f.DepartureTime, f.Price, f.SeatsTotal, f.SeatsAvailable)
	if err != nil {
		t.Fatalf("insert test flight: %v", err)
	}
	return f
}

func newTestBooking(flightID string, seats int) *booking.Booking {
	return &booking.Booking{
		ID:             booking.NewID("bk"),
		FlightID:       flightID,
		PassengerName:  "Rahul Sharma",
		PassengerEmail: "rahul@example.com",
		Seats:          seats,
		Amount:         450000 * int64(seats),
		ExpiresAt:      time.Now().Add(15 * time.Minute),
	}
}

func seatsLeft(t *testing.T, s *Store, flightID string) int {
	t.Helper()
	f, err := s.GetFlight(context.Background(), flightID)
	if err != nil {
		t.Fatalf("get flight: %v", err)
	}
	return f.SeatsAvailable
}

// ---------- flights ----------

func TestSeededFlightsExist(t *testing.T) {
	s := newTestStore(t)

	flights, err := s.ListFlights(context.Background())
	if err != nil {
		t.Fatalf("list flights: %v", err)
	}
	if len(flights) < 10 {
		t.Fatalf("expected at least the 10 seeded flights, got %d", len(flights))
	}
	for _, f := range flights {
		if f.Price <= 0 || f.SeatsAvailable < 0 || f.SeatsAvailable > f.SeatsTotal {
			t.Errorf("flight looks wrong: %+v", f)
		}
	}

	_, err = s.GetFlight(context.Background(), "NOPE-000")
	if !errors.Is(err, ErrFlightNotFound) {
		t.Errorf("expected ErrFlightNotFound, got %v", err)
	}
}

// ---------- CreateBooking ----------

func TestCreateBookingHoldsSeats(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	f := newTestFlight(t, s, 5)
	b := newTestBooking(f.ID, 2)

	if err := s.CreateBooking(ctx, b); err != nil {
		t.Fatalf("create booking: %v", err)
	}
	if b.Status != booking.StatusPendingPayment || b.CreatedAt.IsZero() {
		t.Errorf("booking not filled in: %+v", b)
	}
	if left := seatsLeft(t, s, f.ID); left != 3 {
		t.Errorf("expected 3 seats left, got %d", left)
	}

	got, err := s.GetBooking(ctx, b.ID)
	if err != nil {
		t.Fatalf("get booking: %v", err)
	}
	if got.FlightID != f.ID || got.Seats != 2 || got.Amount != 900000 || got.Status != booking.StatusPendingPayment {
		t.Errorf("unexpected booking: %+v", got)
	}
	if got.PaymentID != "" || got.GatewayOrderID != "" || got.PNR != "" {
		t.Errorf("payment and PNR fields should be empty: %+v", got)
	}
}

func TestCreateBookingNotEnoughSeats(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	f := newTestFlight(t, s, 2)
	b := newTestBooking(f.ID, 3)

	err := s.CreateBooking(ctx, b)
	if !errors.Is(err, ErrNotEnoughSeats) {
		t.Fatalf("expected ErrNotEnoughSeats, got %v", err)
	}
	if left := seatsLeft(t, s, f.ID); left != 2 {
		t.Errorf("no seats should have been held, but %d are left", left)
	}
	if _, err := s.GetBooking(ctx, b.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("no booking should have been saved, got %v", err)
	}
}

func TestCreateBookingUnknownFlight(t *testing.T) {
	s := newTestStore(t)

	err := s.CreateBooking(context.Background(), newTestBooking("NOPE-000", 1))
	if !errors.Is(err, ErrFlightNotFound) {
		t.Fatalf("expected ErrFlightNotFound, got %v", err)
	}
}

// Five buyers rush for the last seat at the same moment. Exactly one may get it.
func TestOnlyOneBuyerGetsTheLastSeat(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	f := newTestFlight(t, s, 1)

	const buyers = 5
	errs := make([]error, buyers)

	var wg sync.WaitGroup
	for i := 0; i < buyers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = s.CreateBooking(ctx, newTestBooking(f.ID, 1))
		}()
	}
	wg.Wait()

	winners, soldOut := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			winners++
		case errors.Is(err, ErrNotEnoughSeats):
			soldOut++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if winners != 1 || soldOut != buyers-1 {
		t.Fatalf("expected 1 winner and %d sold-out, got %d and %d", buyers-1, winners, soldOut)
	}
	if left := seatsLeft(t, s, f.ID); left != 0 {
		t.Errorf("expected 0 seats left, got %d", left)
	}
}

// ---------- UpdateStatus ----------

func TestUpdateStatusConfirmSetsPNRAndKeepsSeats(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	f := newTestFlight(t, s, 5)
	b := newTestBooking(f.ID, 2)
	if err := s.CreateBooking(ctx, b); err != nil {
		t.Fatalf("create: %v", err)
	}

	got, err := s.UpdateStatus(ctx, StatusUpdate{BookingID: b.ID, To: booking.StatusConfirmed, PNR: "K7M2QX"})
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if got.Status != booking.StatusConfirmed || got.PNR != "K7M2QX" {
		t.Errorf("unexpected booking: %+v", got)
	}
	if left := seatsLeft(t, s, f.ID); left != 3 {
		t.Errorf("a confirmed booking keeps its seats: expected 3 left, got %d", left)
	}
}

func TestUpdateStatusReleasesSeatsWhenBookingEnds(t *testing.T) {
	tests := []struct {
		name string
		path []StatusUpdate // moves to apply, in order
	}{
		{"failed", []StatusUpdate{{To: booking.StatusFailed}}},
		{"expired", []StatusUpdate{{To: booking.StatusExpired}}},
		{"cancelled after confirmation", []StatusUpdate{
			{To: booking.StatusConfirmed, PNR: "ABC234"},
			{To: booking.StatusCancelled},
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestStore(t)
			ctx := context.Background()
			f := newTestFlight(t, s, 5)
			b := newTestBooking(f.ID, 2)
			if err := s.CreateBooking(ctx, b); err != nil {
				t.Fatalf("create: %v", err)
			}
			if left := seatsLeft(t, s, f.ID); left != 3 {
				t.Fatalf("expected 3 seats left after booking, got %d", left)
			}

			for _, step := range tt.path {
				step.BookingID = b.ID
				if _, err := s.UpdateStatus(ctx, step); err != nil {
					t.Fatalf("move to %s: %v", step.To, err)
				}
			}

			if left := seatsLeft(t, s, f.ID); left != 5 {
				t.Errorf("seats should be back: expected 5, got %d", left)
			}
		})
	}
}

func TestUpdateStatusRejectsIllegalMoveAndNeverReleasesSeatsTwice(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	f := newTestFlight(t, s, 5)
	b := newTestBooking(f.ID, 2)
	if err := s.CreateBooking(ctx, b); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := s.UpdateStatus(ctx, StatusUpdate{BookingID: b.ID, To: booking.StatusExpired}); err != nil {
		t.Fatalf("expire: %v", err)
	}

	// EXPIRED is final. Neither of these may work, and neither may touch the seats.
	for _, to := range []booking.Status{booking.StatusConfirmed, booking.StatusCancelled} {
		_, err := s.UpdateStatus(ctx, StatusUpdate{BookingID: b.ID, To: to})
		if !errors.Is(err, booking.ErrInvalidTransition) {
			t.Fatalf("EXPIRED -> %s: expected ErrInvalidTransition, got %v", to, err)
		}
	}
	if left := seatsLeft(t, s, f.ID); left != 5 {
		t.Errorf("seats must be released exactly once: expected 5, got %d", left)
	}
	got, _ := s.GetBooking(ctx, b.ID)
	if got.Status != booking.StatusExpired {
		t.Errorf("status should still be EXPIRED, got %s", got.Status)
	}
}

func TestUpdateStatusUnknownBooking(t *testing.T) {
	s := newTestStore(t)

	_, err := s.UpdateStatus(context.Background(), StatusUpdate{BookingID: "bk_nope", To: booking.StatusConfirmed})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

// ---------- AttachPayment ----------

func TestAttachPayment(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	f := newTestFlight(t, s, 5)
	b := newTestBooking(f.ID, 1)
	if err := s.CreateBooking(ctx, b); err != nil {
		t.Fatalf("create: %v", err)
	}

	got, err := s.AttachPayment(ctx, b.ID, "pay_123", "order_456")
	if err != nil {
		t.Fatalf("attach payment: %v", err)
	}
	if got.PaymentID != "pay_123" || got.GatewayOrderID != "order_456" || got.Status != booking.StatusPendingPayment {
		t.Errorf("unexpected booking: %+v", got)
	}

	// Once the booking has ended, it can no longer be paid for.
	if _, err := s.UpdateStatus(ctx, StatusUpdate{BookingID: b.ID, To: booking.StatusExpired}); err != nil {
		t.Fatalf("expire: %v", err)
	}
	_, err = s.AttachPayment(ctx, b.ID, "pay_999", "order_999")
	if !errors.Is(err, booking.ErrNotPayable) {
		t.Fatalf("expected ErrNotPayable, got %v", err)
	}

	_, err = s.AttachPayment(ctx, "bk_nope", "pay_1", "order_1")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

// ---------- ListExpiredIDs ----------

func TestListExpiredIDs(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	f := newTestFlight(t, s, 5)

	old := newTestBooking(f.ID, 1)
	old.ExpiresAt = time.Now().Add(-time.Minute) // time already ran out
	fresh := newTestBooking(f.ID, 1)             // still has 15 minutes
	for _, b := range []*booking.Booking{old, fresh} {
		if err := s.CreateBooking(ctx, b); err != nil {
			t.Fatalf("create: %v", err)
		}
	}

	ids, err := s.ListExpiredIDs(ctx, time.Now(), 1000)
	if err != nil {
		t.Fatalf("list expired: %v", err)
	}
	if !slices.Contains(ids, old.ID) {
		t.Errorf("the overdue booking should be listed")
	}
	if slices.Contains(ids, fresh.ID) {
		t.Errorf("the fresh booking must not be listed")
	}

	// A booking that already ended is no longer "expired and waiting".
	if _, err := s.UpdateStatus(ctx, StatusUpdate{BookingID: old.ID, To: booking.StatusExpired}); err != nil {
		t.Fatalf("expire: %v", err)
	}
	ids, _ = s.ListExpiredIDs(ctx, time.Now(), 1000)
	if slices.Contains(ids, old.ID) {
		t.Errorf("an already expired booking must not be listed again")
	}
}
