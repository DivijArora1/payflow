// Package bookingstore holds all the SQL of the booking app.
package bookingstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"payflow/internal/booking"
)

var (
	ErrNotFound       = errors.New("booking not found")
	ErrFlightNotFound = errors.New("flight not found")
	ErrNotEnoughSeats = errors.New("not enough seats available")
)

// Store wraps the database connection pool.
type Store struct {
	pool *pgxpool.Pool
}

// New creates a Store that uses the given pool.
func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// ---------- flights ----------

const selectFlight = `
	SELECT id, origin, destination, departure_time, price, seats_total, seats_available
	FROM flights`

// scanFlight works for both a single row and a row inside a result set.
func scanFlight(row pgx.Row) (*booking.Flight, error) {
	var f booking.Flight
	err := row.Scan(&f.ID, &f.Origin, &f.Destination, &f.DepartureTime, &f.Price, &f.SeatsTotal, &f.SeatsAvailable)
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// ListFlights returns all flights, earliest departure first.
func (s *Store) ListFlights(ctx context.Context) ([]booking.Flight, error) {
	rows, err := s.pool.Query(ctx, selectFlight+` ORDER BY departure_time, id`)
	if err != nil {
		return nil, fmt.Errorf("list flights: %w", err)
	}
	defer rows.Close()

	var flights []booking.Flight
	for rows.Next() {
		f, err := scanFlight(rows)
		if err != nil {
			return nil, fmt.Errorf("scan flight: %w", err)
		}
		flights = append(flights, *f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read flights: %w", err)
	}
	return flights, nil
}

// GetFlight loads one flight, or returns ErrFlightNotFound.
func (s *Store) GetFlight(ctx context.Context, id string) (*booking.Flight, error) {
	f, err := scanFlight(s.pool.QueryRow(ctx, selectFlight+` WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrFlightNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get flight: %w", err)
	}
	return f, nil
}

// ---------- bookings ----------

// The columns we read for a booking. COALESCE turns NULL into an empty string.
const bookingColumns = `id, flight_id, passenger_name, passenger_email, seats, amount, status,
	COALESCE(payment_id, ''), COALESCE(gateway_order_id, ''), COALESCE(pnr, ''),
	expires_at, created_at, updated_at`

const selectBooking = `SELECT ` + bookingColumns + ` FROM bookings`

func scanBooking(row pgx.Row) (*booking.Booking, error) {
	var b booking.Booking
	var status string
	err := row.Scan(
		&b.ID, &b.FlightID, &b.PassengerName, &b.PassengerEmail, &b.Seats, &b.Amount, &status,
		&b.PaymentID, &b.GatewayOrderID, &b.PNR,
		&b.ExpiresAt, &b.CreatedAt, &b.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	b.Status = booking.Status(status)
	return &b, nil
}

// CreateBooking holds the seats and saves the booking in ONE transaction.
// The booking always starts as PENDING_PAYMENT.
//
// It returns ErrFlightNotFound or ErrNotEnoughSeats if it cannot proceed; in
// that case nothing is saved and no seats are held.
func (s *Store) CreateBooking(ctx context.Context, b *booking.Booking) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	// Hold the seats. This single statement checks AND subtracts, so two buyers
	// can never both take the last seat: the second one waits for the first
	// to finish, then sees zero seats left and matches no row.
	tag, err := tx.Exec(ctx, `
		UPDATE flights
		SET seats_available = seats_available - $2
		WHERE id = $1 AND seats_available >= $2`,
		b.FlightID, b.Seats)
	if err != nil {
		return fmt.Errorf("hold seats: %w", err)
	}
	if tag.RowsAffected() == 0 {
		// No row changed: either the flight does not exist, or it is sold out.
		var exists int
		err := tx.QueryRow(ctx, `SELECT 1 FROM flights WHERE id = $1`, b.FlightID).Scan(&exists)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrFlightNotFound
		}
		if err != nil {
			return fmt.Errorf("check flight: %w", err)
		}
		return ErrNotEnoughSeats
	}

	b.Status = booking.StatusPendingPayment
	err = tx.QueryRow(ctx, `
		INSERT INTO bookings (id, flight_id, passenger_name, passenger_email, seats, amount, status, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING created_at, updated_at`,
		b.ID, b.FlightID, b.PassengerName, b.PassengerEmail, b.Seats, b.Amount, string(b.Status), b.ExpiresAt,
	).Scan(&b.CreatedAt, &b.UpdatedAt)
	if err != nil {
		return fmt.Errorf("insert booking: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// GetBooking loads one booking, or returns ErrNotFound.
func (s *Store) GetBooking(ctx context.Context, id string) (*booking.Booking, error) {
	b, err := scanBooking(s.pool.QueryRow(ctx, selectBooking+` WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get booking: %w", err)
	}
	return b, nil
}

// StatusUpdate describes one status change.
type StatusUpdate struct {
	BookingID string
	To        booking.Status
	PNR       string // optional: the ticket number, set when moving to CONFIRMED
}

// UpdateStatus moves a booking to a new status.
//
// In ONE transaction it locks the booking, checks the move against the
// rulebook, updates the status and, if the booking ends (FAILED, EXPIRED,
// CANCELLED), gives its seats back to the flight.
func (s *Store) UpdateStatus(ctx context.Context, u StatusUpdate) (*booking.Booking, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	// Lock the row so two updates for the same booking cannot overlap.
	var current, flightID string
	var seats int
	err = tx.QueryRow(ctx,
		`SELECT status, flight_id, seats FROM bookings WHERE id = $1 FOR UPDATE`, u.BookingID,
	).Scan(&current, &flightID, &seats)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("lock booking: %w", err)
	}

	if err := booking.Validate(booking.Status(current), u.To); err != nil {
		return nil, err
	}

	// An empty PNR keeps the existing value.
	_, err = tx.Exec(ctx, `
		UPDATE bookings
		SET status = $2,
		    pnr = COALESCE(NULLIF($3, ''), pnr),
		    updated_at = now()
		WHERE id = $1`,
		u.BookingID, string(u.To), u.PNR)
	if err != nil {
		return nil, fmt.Errorf("update booking: %w", err)
	}

	if u.To.ReleasesSeats() {
		_, err = tx.Exec(ctx,
			`UPDATE flights SET seats_available = seats_available + $2 WHERE id = $1`,
			flightID, seats)
		if err != nil {
			return nil, fmt.Errorf("release seats: %w", err)
		}
	}

	updated, err := scanBooking(tx.QueryRow(ctx, selectBooking+` WHERE id = $1`, u.BookingID))
	if err != nil {
		return nil, fmt.Errorf("reload booking: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return updated, nil
}

// AttachPayment records the PayFlow payment for a booking that is still
// waiting for payment. The booking's status does not change.
//
// It returns ErrNotFound if the booking does not exist, or
// booking.ErrNotPayable if it is no longer PENDING_PAYMENT.
func (s *Store) AttachPayment(ctx context.Context, bookingID, paymentID, gatewayOrderID string) (*booking.Booking, error) {
	b, err := scanBooking(s.pool.QueryRow(ctx, `
		UPDATE bookings
		SET payment_id = $2,
		    gateway_order_id = NULLIF($3, ''),
		    updated_at = now()
		WHERE id = $1 AND status = 'PENDING_PAYMENT'
		RETURNING `+bookingColumns,
		bookingID, paymentID, gatewayOrderID))
	if err == nil {
		return b, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("attach payment: %w", err)
	}

	// No row updated: the booking is missing, or it is not waiting for payment.
	var status string
	err = s.pool.QueryRow(ctx, `SELECT status FROM bookings WHERE id = $1`, bookingID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("check booking: %w", err)
	}
	return nil, fmt.Errorf("%w: booking is %s", booking.ErrNotPayable, status)
}

// ListExpiredIDs returns the IDs of unpaid bookings whose time has run out,
// oldest first. A background job (Step 10) will expire them.
func (s *Store) ListExpiredIDs(ctx context.Context, now time.Time, limit int) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id FROM bookings
		WHERE status = 'PENDING_PAYMENT' AND expires_at < $1
		ORDER BY expires_at
		LIMIT $2`, now, limit)
	if err != nil {
		return nil, fmt.Errorf("list expired: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read ids: %w", err)
	}
	return ids, nil
}
