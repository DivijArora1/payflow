// Package store holds all the SQL. Nothing else in PayFlow talks to Postgres directly.
package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"payflow/internal/payment"
)

// ErrNotFound is returned when a payment ID does not exist.
var ErrNotFound = errors.New("payment not found")

// Store wraps the database connection pool.
type Store struct {
	pool *pgxpool.Pool
}

// New creates a Store that uses the given pool.
func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// The columns we read for a payment. COALESCE turns NULL into an empty string,
// because Go strings cannot hold NULL.
const selectPayment = `
	SELECT id, reference_id, amount, currency, status,
	       COALESCE(gateway_order_id, ''), COALESCE(callback_url, ''),
	       refunded_amount, created_at, updated_at
	FROM payments`

// scanPayment copies one database row into a Payment.
func scanPayment(row pgx.Row) (*payment.Payment, error) {
	var p payment.Payment
	var status string
	err := row.Scan(
		&p.ID, &p.ReferenceID, &p.Amount, &p.Currency, &status,
		&p.GatewayOrderID, &p.CallbackURL,
		&p.RefundedAmount, &p.CreatedAt, &p.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	p.Status = payment.Status(status)
	return &p, nil
}

// InsertPayment saves a new payment AND its first ledger row in one transaction.
// It fills in p.CreatedAt and p.UpdatedAt from the database.
func (s *Store) InsertPayment(ctx context.Context, p *payment.Payment) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	// If we return early with an error, this undoes everything.
	// After a successful Commit it does nothing.
	defer tx.Rollback(ctx)

	err = tx.QueryRow(ctx, `
		INSERT INTO payments (id, reference_id, amount, currency, status, gateway_order_id, callback_url)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), NULLIF($7, ''))
		RETURNING created_at, updated_at`,
		p.ID, p.ReferenceID, p.Amount, p.Currency, string(p.Status), p.GatewayOrderID, p.CallbackURL,
	).Scan(&p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return fmt.Errorf("insert payment: %w", err)
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO payment_events (payment_id, from_status, to_status, source)
		VALUES ($1, NULL, $2, $3)`,
		p.ID, string(p.Status), payment.SourceAPI,
	)
	if err != nil {
		return fmt.Errorf("insert ledger row: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// GetPayment loads one payment by ID. It returns ErrNotFound if there is none.
func (s *Store) GetPayment(ctx context.Context, id string) (*payment.Payment, error) {
	p, err := scanPayment(s.pool.QueryRow(ctx, selectPayment+` WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get payment: %w", err)
	}
	return p, nil
}

// StatusUpdate describes one status change.
type StatusUpdate struct {
	PaymentID      string
	To             payment.Status
	Source         string // payment.SourceAPI, SourceWebhook or SourceSystem
	GatewayOrderID string // optional: saved when the gateway order is created
	GatewayEventID string // optional: the gateway's event ID for webhook updates
}

// UpdateStatus moves a payment to a new status.
//
// In ONE transaction it locks the row, checks the move against the state
// machine, updates the payment and writes a ledger row. Either all of that
// happens or none of it does.
func (s *Store) UpdateStatus(ctx context.Context, u StatusUpdate) (*payment.Payment, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	// FOR UPDATE locks this row. A second request for the same payment waits
	// here until we commit, so two updates can never overlap.
	var current string
	err = tx.QueryRow(ctx, `SELECT status FROM payments WHERE id = $1 FOR UPDATE`, u.PaymentID).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("lock payment: %w", err)
	}

	// Ask the rulebook in state.go whether this move is allowed.
	if err := payment.Validate(payment.Status(current), u.To); err != nil {
		return nil, err
	}

	// An empty GatewayOrderID keeps the existing value.
	_, err = tx.Exec(ctx, `
		UPDATE payments
		SET status = $2,
		    gateway_order_id = COALESCE(NULLIF($3, ''), gateway_order_id),
		    updated_at = now()
		WHERE id = $1`,
		u.PaymentID, string(u.To), u.GatewayOrderID,
	)
	if err != nil {
		return nil, fmt.Errorf("update payment: %w", err)
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO payment_events (payment_id, from_status, to_status, source, gateway_event_id)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''))`,
		u.PaymentID, current, string(u.To), u.Source, u.GatewayEventID,
	)
	if err != nil {
		return nil, fmt.Errorf("insert ledger row: %w", err)
	}

	updated, err := scanPayment(tx.QueryRow(ctx, selectPayment+` WHERE id = $1`, u.PaymentID))
	if err != nil {
		return nil, fmt.Errorf("reload payment: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return updated, nil
}

// ListEvents returns the ledger for one payment, oldest first.
func (s *Store) ListEvents(ctx context.Context, paymentID string) ([]payment.Event, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, payment_id, COALESCE(from_status, ''), to_status, source,
		       COALESCE(gateway_event_id, ''), created_at
		FROM payment_events
		WHERE payment_id = $1
		ORDER BY id`, paymentID)
	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}
	defer rows.Close()

	var events []payment.Event
	for rows.Next() {
		var e payment.Event
		var from, to string
		if err := rows.Scan(&e.ID, &e.PaymentID, &from, &to, &e.Source, &e.GatewayEventID, &e.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan event: %w", err)
		}
		e.FromStatus = payment.Status(from)
		e.ToStatus = payment.Status(to)
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read events: %w", err)
	}
	return events, nil
}

// GetPaymentByGatewayOrderID finds the payment that owns a gateway order.
// A webhook identifies a payment only by the gateway's order ID, not by our ID.
func (s *Store) GetPaymentByGatewayOrderID(ctx context.Context, orderID string) (*payment.Payment, error) {
	p, err := scanPayment(s.pool.QueryRow(ctx, selectPayment+` WHERE gateway_order_id = $1`, orderID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get payment by order: %w", err)
	}
	return p, nil
}
