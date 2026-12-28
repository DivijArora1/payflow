package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"payflow/internal/gateway"
	"payflow/internal/payment"
	"payflow/internal/store"
)

// ---------- test helpers: fakes that replace the database and the gateway ----------

// fakeStore keeps payments in memory. It still enforces the state machine,
// so it behaves like the real store for the cases we care about.
type fakeStore struct {
	payments   map[string]*payment.Payment
	updates    []store.StatusUpdate // every status change, in order
	failInsert bool
}

func newFakeStore() *fakeStore {
	return &fakeStore{payments: map[string]*payment.Payment{}}
}

func (f *fakeStore) InsertPayment(_ context.Context, p *payment.Payment) error {
	if f.failInsert {
		return errors.New("db is down")
	}
	cp := *p
	f.payments[p.ID] = &cp
	return nil
}

func (f *fakeStore) GetPayment(_ context.Context, id string) (*payment.Payment, error) {
	p, ok := f.payments[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *p
	return &cp, nil
}

func (f *fakeStore) GetPaymentByGatewayOrderID(_ context.Context, orderID string) (*payment.Payment, error) {
	for _, p := range f.payments {
		if p.GatewayOrderID == orderID {
			cp := *p
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (f *fakeStore) UpdateStatus(_ context.Context, u store.StatusUpdate) (*payment.Payment, error) {
	p, ok := f.payments[u.PaymentID]
	if !ok {
		return nil, store.ErrNotFound
	}
	if err := payment.Validate(p.Status, u.To); err != nil {
		return nil, err
	}
	p.Status = u.To
	if u.GatewayOrderID != "" {
		p.GatewayOrderID = u.GatewayOrderID
	}
	f.updates = append(f.updates, u)
	cp := *p
	return &cp, nil
}

// spyGateway records how it was called and can be told to fail.
type spyGateway struct {
	calls   int
	lastReq gateway.CreateOrderRequest
	fail    bool
}

func (g *spyGateway) CreateOrder(_ context.Context, req gateway.CreateOrderRequest) (gateway.CreateOrderResponse, error) {
	g.calls++
	g.lastReq = req
	if g.fail {
		return gateway.CreateOrderResponse{}, fmt.Errorf("%w: boom", gateway.ErrGateway)
	}
	return gateway.CreateOrderResponse{OrderID: "order_spy_1"}, nil
}

func (g *spyGateway) Refund(_ context.Context, _ gateway.RefundRequest) (gateway.RefundResponse, error) {
	return gateway.RefundResponse{RefundID: "rfnd_spy_1"}, nil
}

func validInput() CreatePaymentInput {
	return CreatePaymentInput{
		Amount:      500000,
		Currency:    "INR",
		ReferenceID: "bk_9f2a41",
		CallbackURL: "http://localhost:8081/webhooks/payment",
	}
}

// ---------- CreatePayment / GetPayment ----------

func TestCreatePaymentHappyPath(t *testing.T) {
	fs, gw := newFakeStore(), &spyGateway{}
	svc := New(fs, gw)

	p, err := svc.CreatePayment(context.Background(), validInput())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if p.Status != payment.StatusPending {
		t.Errorf("expected PENDING, got %s", p.Status)
	}
	if p.GatewayOrderID != "order_spy_1" {
		t.Errorf("gateway order ID not saved: %q", p.GatewayOrderID)
	}
	if !strings.HasPrefix(p.ID, "pay_") || p.ReferenceID != "bk_9f2a41" {
		t.Errorf("unexpected payment: %+v", p)
	}

	// The gateway was called once, with our payment ID as the receipt.
	if gw.calls != 1 {
		t.Errorf("expected 1 gateway call, got %d", gw.calls)
	}
	if gw.lastReq.Receipt != p.ID || gw.lastReq.Amount != 500000 || gw.lastReq.Currency != "INR" {
		t.Errorf("gateway got the wrong request: %+v", gw.lastReq)
	}

	// Exactly one status change: CREATED -> PENDING.
	if len(fs.updates) != 1 || fs.updates[0].To != payment.StatusPending || fs.updates[0].Source != payment.SourceAPI {
		t.Errorf("unexpected status updates: %+v", fs.updates)
	}
	if fs.payments[p.ID].Status != payment.StatusPending {
		t.Errorf("stored payment is not PENDING")
	}
}

func TestCreatePaymentRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*CreatePaymentInput)
	}{
		{"zero amount", func(in *CreatePaymentInput) { in.Amount = 0 }},
		{"negative amount", func(in *CreatePaymentInput) { in.Amount = -100 }},
		{"unsupported currency", func(in *CreatePaymentInput) { in.Currency = "USD" }},
		{"empty reference", func(in *CreatePaymentInput) { in.ReferenceID = "   " }},
		{"callback is not a URL", func(in *CreatePaymentInput) { in.CallbackURL = "not a url" }},
		{"callback has wrong scheme", func(in *CreatePaymentInput) { in.CallbackURL = "ftp://example.com/hook" }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs, gw := newFakeStore(), &spyGateway{}
			svc := New(fs, gw)

			in := validInput()
			tt.mutate(&in)

			_, err := svc.CreatePayment(context.Background(), in)
			if !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("expected ErrInvalidInput, got %v", err)
			}
			if len(fs.payments) != 0 {
				t.Errorf("nothing should be saved, but found %d payments", len(fs.payments))
			}
			if gw.calls != 0 {
				t.Errorf("gateway must not be called, got %d calls", gw.calls)
			}
		})
	}
}

func TestCreatePaymentGatewayFailureMarksPaymentFailed(t *testing.T) {
	fs, gw := newFakeStore(), &spyGateway{fail: true}
	svc := New(fs, gw)

	p, err := svc.CreatePayment(context.Background(), validInput())
	if !errors.Is(err, ErrGatewayFailed) {
		t.Fatalf("expected ErrGatewayFailed, got %v", err)
	}
	if !errors.Is(err, gateway.ErrGateway) {
		t.Errorf("the original gateway error should still be inside: %v", err)
	}
	if p != nil {
		t.Errorf("expected no payment to be returned, got %+v", p)
	}

	// The attempt must still be on record, as FAILED.
	if len(fs.payments) != 1 {
		t.Fatalf("expected 1 saved payment, got %d", len(fs.payments))
	}
	for _, saved := range fs.payments {
		if saved.Status != payment.StatusFailed {
			t.Errorf("expected FAILED, got %s", saved.Status)
		}
	}
	if len(fs.updates) != 1 || fs.updates[0].To != payment.StatusFailed || fs.updates[0].Source != payment.SourceSystem {
		t.Errorf("unexpected status updates: %+v", fs.updates)
	}
}

func TestCreatePaymentStopsWhenSaveFails(t *testing.T) {
	fs, gw := newFakeStore(), &spyGateway{}
	fs.failInsert = true
	svc := New(fs, gw)

	_, err := svc.CreatePayment(context.Background(), validInput())
	if err == nil {
		t.Fatal("expected an error")
	}
	if errors.Is(err, ErrGatewayFailed) {
		t.Errorf("this is a database error, not a gateway error: %v", err)
	}
	if gw.calls != 0 {
		t.Errorf("gateway must not be called when saving fails, got %d calls", gw.calls)
	}
}

func TestGetPayment(t *testing.T) {
	fs, gw := newFakeStore(), &spyGateway{}
	svc := New(fs, gw)
	ctx := context.Background()

	created, err := svc.CreatePayment(ctx, validInput())
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	got, err := svc.GetPayment(ctx, created.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.ID != created.ID || got.Status != payment.StatusPending {
		t.Errorf("unexpected payment: %+v", got)
	}

	_, err = svc.GetPayment(ctx, "pay_does_not_exist")
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

// ---------- HandleGatewayEvent (the webhook) ----------

// newPendingPayment creates a payment and returns it in PENDING,
// with the spy gateway's order ID "order_spy_1".
func newPendingPayment(t *testing.T) (*Service, *fakeStore, *payment.Payment) {
	t.Helper()
	fs := newFakeStore()
	svc := New(fs, &spyGateway{})

	p, err := svc.CreatePayment(context.Background(), validInput())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	return svc, fs, p
}

func TestHandleGatewayEventCapturedMovesToSuccess(t *testing.T) {
	svc, fs, p := newPendingPayment(t)

	got, err := svc.HandleGatewayEvent(context.Background(), GatewayEventInput{
		EventID:        "evt_1",
		Type:           EventPaymentCaptured,
		GatewayOrderID: p.GatewayOrderID,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.ID != p.ID || got.Status != payment.StatusSuccess {
		t.Errorf("unexpected payment: %+v", got)
	}

	// Two updates in total: CREATED -> PENDING, then PENDING -> SUCCESS from the webhook.
	if len(fs.updates) != 2 {
		t.Fatalf("expected 2 status updates, got %d", len(fs.updates))
	}
	last := fs.updates[1]
	if last.To != payment.StatusSuccess || last.Source != payment.SourceWebhook || last.GatewayEventID != "evt_1" {
		t.Errorf("unexpected webhook update: %+v", last)
	}
}

func TestHandleGatewayEventFailedMovesToFailed(t *testing.T) {
	svc, _, p := newPendingPayment(t)

	got, err := svc.HandleGatewayEvent(context.Background(), GatewayEventInput{
		EventID:        "evt_2",
		Type:           EventPaymentFailed,
		GatewayOrderID: p.GatewayOrderID,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Status != payment.StatusFailed {
		t.Errorf("expected FAILED, got %s", got.Status)
	}
}

func TestHandleGatewayEventRepeatedIsHarmless(t *testing.T) {
	svc, fs, p := newPendingPayment(t)
	in := GatewayEventInput{EventID: "evt_1", Type: EventPaymentCaptured, GatewayOrderID: p.GatewayOrderID}

	if _, err := svc.HandleGatewayEvent(context.Background(), in); err != nil {
		t.Fatalf("first delivery: %v", err)
	}
	got, err := svc.HandleGatewayEvent(context.Background(), in)
	if err != nil {
		t.Fatalf("second delivery should be accepted, got %v", err)
	}
	if got.Status != payment.StatusSuccess {
		t.Errorf("expected SUCCESS, got %s", got.Status)
	}
	if len(fs.updates) != 2 {
		t.Errorf("the repeat must not add a status change, got %d updates", len(fs.updates))
	}
}

func TestHandleGatewayEventRejectsBadInput(t *testing.T) {
	tests := []struct {
		name string
		in   GatewayEventInput
	}{
		{"missing event id", GatewayEventInput{Type: EventPaymentCaptured, GatewayOrderID: "order_spy_1"}},
		{"missing order id", GatewayEventInput{EventID: "evt_1", Type: EventPaymentCaptured}},
		{"unsupported type", GatewayEventInput{EventID: "evt_1", Type: "payment.exploded", GatewayOrderID: "order_spy_1"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, fs, _ := newPendingPayment(t)

			_, err := svc.HandleGatewayEvent(context.Background(), tt.in)
			if !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("expected ErrInvalidInput, got %v", err)
			}
			if len(fs.updates) != 1 { // only the CREATED -> PENDING from setup
				t.Errorf("payment must not change, got %d updates", len(fs.updates))
			}
		})
	}
}

func TestHandleGatewayEventUnknownOrder(t *testing.T) {
	svc, _, _ := newPendingPayment(t)

	_, err := svc.HandleGatewayEvent(context.Background(), GatewayEventInput{
		EventID: "evt_1", Type: EventPaymentCaptured, GatewayOrderID: "order_nobody_has_this",
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestHandleGatewayEventContradictingResultIsRefused(t *testing.T) {
	svc, _, p := newPendingPayment(t)
	ctx := context.Background()

	if _, err := svc.HandleGatewayEvent(ctx, GatewayEventInput{
		EventID: "evt_1", Type: EventPaymentCaptured, GatewayOrderID: p.GatewayOrderID,
	}); err != nil {
		t.Fatalf("capture: %v", err)
	}

	// A later "failed" event for a payment that already SUCCEEDED must not flip it.
	_, err := svc.HandleGatewayEvent(ctx, GatewayEventInput{
		EventID: "evt_2", Type: EventPaymentFailed, GatewayOrderID: p.GatewayOrderID,
	})
	if !errors.Is(err, payment.ErrInvalidTransition) {
		t.Fatalf("expected ErrInvalidTransition, got %v", err)
	}

	got, _ := svc.GetPayment(ctx, p.ID)
	if got.Status != payment.StatusSuccess {
		t.Errorf("payment should still be SUCCESS, got %s", got.Status)
	}
}
