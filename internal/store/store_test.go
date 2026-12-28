package store

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"payflow/internal/payment"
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

	return New(pool)
}

// newTestPayment inserts a fresh payment and deletes it when the test ends.
func newTestPayment(t *testing.T, s *Store) *payment.Payment {
	t.Helper()
	ctx := context.Background()

	p := &payment.Payment{
		ID:          payment.NewID("pay"),
		ReferenceID: "bk_test",
		Amount:      500000,
		Currency:    "INR",
		Status:      payment.StatusCreated,
		CallbackURL: "http://localhost:8081/webhooks/payment",
	}

	t.Cleanup(func() {
		_, _ = s.pool.Exec(ctx, `DELETE FROM payment_events WHERE payment_id = $1`, p.ID)
		_, _ = s.pool.Exec(ctx, `DELETE FROM payments WHERE id = $1`, p.ID)
	})

	if err := s.InsertPayment(ctx, p); err != nil {
		t.Fatalf("insert payment: %v", err)
	}
	return p
}

func TestInsertAndGetPayment(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p := newTestPayment(t, s)

	got, err := s.GetPayment(ctx, p.ID)
	if err != nil {
		t.Fatalf("get payment: %v", err)
	}
	if got.Amount != 500000 || got.Currency != "INR" || got.Status != payment.StatusCreated {
		t.Errorf("unexpected payment: %+v", got)
	}
	if got.ReferenceID != "bk_test" || got.CallbackURL == "" {
		t.Errorf("reference or callback not saved: %+v", got)
	}
	if got.GatewayOrderID != "" {
		t.Errorf("expected empty gateway order ID, got %q", got.GatewayOrderID)
	}

	events, err := s.ListEvents(ctx, p.ID)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(events) != 1 || events[0].FromStatus != "" || events[0].ToStatus != payment.StatusCreated {
		t.Errorf("expected one CREATED ledger row, got %+v", events)
	}
}

func TestGetPaymentNotFound(t *testing.T) {
	s := newTestStore(t)

	_, err := s.GetPayment(context.Background(), "pay_does_not_exist")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestUpdateStatusHappyPath(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p := newTestPayment(t, s)
	orderID := payment.NewID("order_test")

	pending, err := s.UpdateStatus(ctx, StatusUpdate{
		PaymentID:      p.ID,
		To:             payment.StatusPending,
		Source:         payment.SourceAPI,
		GatewayOrderID: orderID,
	})
	if err != nil {
		t.Fatalf("move to PENDING: %v", err)
	}
	if pending.Status != payment.StatusPending || pending.GatewayOrderID != orderID {
		t.Errorf("unexpected payment after PENDING: %+v", pending)
	}

	// No GatewayOrderID this time: the saved one must be kept.
	success, err := s.UpdateStatus(ctx, StatusUpdate{
		PaymentID:      p.ID,
		To:             payment.StatusSuccess,
		Source:         payment.SourceWebhook,
		GatewayEventID: "evt_test_1",
	})
	if err != nil {
		t.Fatalf("move to SUCCESS: %v", err)
	}
	if success.Status != payment.StatusSuccess || success.GatewayOrderID != orderID {
		t.Errorf("unexpected payment after SUCCESS: %+v", success)
	}

	events, err := s.ListEvents(ctx, p.ID)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	want := []payment.Status{payment.StatusCreated, payment.StatusPending, payment.StatusSuccess}
	if len(events) != len(want) {
		t.Fatalf("expected %d ledger rows, got %d: %+v", len(want), len(events), events)
	}
	for i, e := range events {
		if e.ToStatus != want[i] {
			t.Errorf("ledger row %d: expected %s, got %s", i, want[i], e.ToStatus)
		}
	}
	if events[2].Source != payment.SourceWebhook || events[2].GatewayEventID != "evt_test_1" {
		t.Errorf("webhook details not saved in ledger: %+v", events[2])
	}
}

func TestUpdateStatusRejectsIllegalMove(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p := newTestPayment(t, s)

	// CREATED -> SUCCESS skips PENDING, so it must be refused.
	_, err := s.UpdateStatus(ctx, StatusUpdate{
		PaymentID: p.ID,
		To:        payment.StatusSuccess,
		Source:    payment.SourceWebhook,
	})
	if !errors.Is(err, payment.ErrInvalidTransition) {
		t.Fatalf("expected ErrInvalidTransition, got %v", err)
	}

	// Nothing may have changed: same status, still one ledger row.
	got, _ := s.GetPayment(ctx, p.ID)
	if got.Status != payment.StatusCreated {
		t.Errorf("status changed to %s despite the error", got.Status)
	}
	events, _ := s.ListEvents(ctx, p.ID)
	if len(events) != 1 {
		t.Errorf("expected 1 ledger row, got %d", len(events))
	}
}

func TestUpdateStatusUnknownPayment(t *testing.T) {
	s := newTestStore(t)

	_, err := s.UpdateStatus(context.Background(), StatusUpdate{
		PaymentID: "pay_does_not_exist",
		To:        payment.StatusPending,
		Source:    payment.SourceAPI,
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

// Two requests try to finish the same payment at the same moment:
// one says SUCCESS, the other says FAILED. Exactly one may win.
func TestConcurrentUpdatesOnlyOneWins(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p := newTestPayment(t, s)

	if _, err := s.UpdateStatus(ctx, StatusUpdate{
		PaymentID: p.ID, To: payment.StatusPending, Source: payment.SourceAPI,
	}); err != nil {
		t.Fatalf("move to PENDING: %v", err)
	}

	targets := []payment.Status{payment.StatusSuccess, payment.StatusFailed}
	errs := make([]error, len(targets))

	var wg sync.WaitGroup
	for i, to := range targets {
		wg.Add(1)
		go func(i int, to payment.Status) {
			defer wg.Done()
			_, errs[i] = s.UpdateStatus(ctx, StatusUpdate{
				PaymentID: p.ID, To: to, Source: payment.SourceWebhook,
			})
		}(i, to)
	}
	wg.Wait()

	wins, rejected := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			wins++
		case errors.Is(err, payment.ErrInvalidTransition):
			rejected++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if wins != 1 || rejected != 1 {
		t.Fatalf("expected 1 winner and 1 rejection, got %d and %d", wins, rejected)
	}

	events, _ := s.ListEvents(ctx, p.ID)
	if len(events) != 3 { // CREATED, PENDING, and exactly one final status
		t.Errorf("expected 3 ledger rows, got %d", len(events))
	}
}

func TestGetPaymentByGatewayOrderID(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p := newTestPayment(t, s)
	orderID := payment.NewID("order_test")

	if _, err := s.UpdateStatus(ctx, StatusUpdate{
		PaymentID:      p.ID,
		To:             payment.StatusPending,
		Source:         payment.SourceAPI,
		GatewayOrderID: orderID,
	}); err != nil {
		t.Fatalf("move to PENDING: %v", err)
	}

	got, err := s.GetPaymentByGatewayOrderID(ctx, orderID)
	if err != nil {
		t.Fatalf("get by order ID: %v", err)
	}
	if got.ID != p.ID {
		t.Errorf("expected payment %s, got %s", p.ID, got.ID)
	}

	_, err = s.GetPaymentByGatewayOrderID(ctx, "order_does_not_exist")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}
