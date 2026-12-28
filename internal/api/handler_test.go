package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"payflow/internal/payment"
	"payflow/internal/service"
)

// ---------- helpers ----------

// fakeService stands in for the real service, so no database is needed.
type fakeService struct {
	createCalls  int
	createIn     service.CreatePaymentInput
	createResult *payment.Payment
	createErr    error

	getResult *payment.Payment
	getErr    error

	eventCalls  int
	eventIn     service.GatewayEventInput
	eventResult *payment.Payment
	eventErr    error
}

func (f *fakeService) CreatePayment(_ context.Context, in service.CreatePaymentInput) (*payment.Payment, error) {
	f.createCalls++
	f.createIn = in
	return f.createResult, f.createErr
}

func (f *fakeService) GetPayment(_ context.Context, _ string) (*payment.Payment, error) {
	return f.getResult, f.getErr
}

func (f *fakeService) HandleGatewayEvent(_ context.Context, in service.GatewayEventInput) (*payment.Payment, error) {
	f.eventCalls++
	f.eventIn = in
	return f.eventResult, f.eventErr
}

func newMux(svc PaymentService) *http.ServeMux {
	mux := http.NewServeMux()
	New(svc).Routes(mux)
	return mux
}

// do sends a request through the router and returns the recorded response.
func do(mux *http.ServeMux, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&m); err != nil {
		t.Fatalf("response is not valid JSON: %v", err)
	}
	return m
}

func samplePayment() *payment.Payment {
	now := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
	return &payment.Payment{
		ID:             "pay_abc123",
		ReferenceID:    "bk_1",
		Amount:         500000,
		Currency:       "INR",
		Status:         payment.StatusPending,
		GatewayOrderID: "order_1",
		CallbackURL:    "http://x.test/hook",
		CreatedAt:      now,
		UpdatedAt:      now,
	}
}

// ---------- POST /payments ----------

func TestCreatePaymentSuccess(t *testing.T) {
	fake := &fakeService{createResult: samplePayment()}
	mux := newMux(fake)

	// Note the lowercase "inr" and the spaces: the handler tidies them.
	rec := do(mux, "POST", "/payments",
		`{"amount":500000,"currency":"inr","reference_id":" bk_1 ","callback_url":"http://x.test/hook"}`)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("unexpected Content-Type: %q", ct)
	}

	body := decode(t, rec)
	if body["id"] != "pay_abc123" || body["status"] != "PENDING" || body["gateway_order_id"] != "order_1" {
		t.Errorf("unexpected body: %v", body)
	}
	if body["amount"] != float64(500000) { // JSON numbers decode as float64
		t.Errorf("unexpected amount: %v", body["amount"])
	}

	// The service must have received the tidied-up values.
	want := service.CreatePaymentInput{
		Amount: 500000, Currency: "INR", ReferenceID: "bk_1", CallbackURL: "http://x.test/hook",
	}
	if fake.createIn != want {
		t.Errorf("service got %+v, want %+v", fake.createIn, want)
	}
}

func TestCreatePaymentRejectsBadBody(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"empty body", ``},
		{"not JSON", `{bad`},
		{"unknown field (typo)", `{"ammount":5,"currency":"INR","reference_id":"x"}`},
		{"amount is a decimal", `{"amount":10.5,"currency":"INR","reference_id":"x"}`},
		{"amount is a string", `{"amount":"500","currency":"INR","reference_id":"x"}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeService{}
			rec := do(newMux(fake), "POST", "/payments", tt.body)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
			}
			if _, ok := decode(t, rec)["error"]; !ok {
				t.Errorf("expected an error field in the response")
			}
			if fake.createCalls != 0 {
				t.Errorf("service must not be called for a bad body")
			}
		})
	}
}

func TestCreatePaymentMapsServiceErrors(t *testing.T) {
	tests := []struct {
		name         string
		err          error
		wantStatus   int
		wantContains string
	}{
		{
			"invalid input",
			fmt.Errorf("%w: amount must be greater than 0", service.ErrInvalidInput),
			http.StatusBadRequest,
			"amount must be greater than 0",
		},
		{
			"gateway failure",
			fmt.Errorf("%w: %w", service.ErrGatewayFailed, errors.New("timeout")),
			http.StatusBadGateway,
			"payment gateway unavailable",
		},
		{
			"unexpected error",
			errors.New("db exploded"),
			http.StatusInternalServerError,
			"internal server error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeService{createErr: tt.err}
			rec := do(newMux(fake), "POST", "/payments",
				`{"amount":1,"currency":"INR","reference_id":"x"}`)

			if rec.Code != tt.wantStatus {
				t.Fatalf("expected %d, got %d", tt.wantStatus, rec.Code)
			}
			msg, _ := decode(t, rec)["error"].(string)
			if !strings.Contains(msg, tt.wantContains) {
				t.Errorf("error message %q should contain %q", msg, tt.wantContains)
			}
			// Internal details must never reach the caller.
			if strings.Contains(msg, "db exploded") || strings.Contains(msg, "timeout") {
				t.Errorf("internal details leaked: %q", msg)
			}
		})
	}
}

// ---------- GET /payments/{id} ----------

func TestGetPaymentSuccess(t *testing.T) {
	mux := newMux(&fakeService{getResult: samplePayment()})

	rec := do(mux, "GET", "/payments/pay_abc123", "")

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := decode(t, rec)
	if body["id"] != "pay_abc123" || body["status"] != "PENDING" || body["currency"] != "INR" {
		t.Errorf("unexpected body: %v", body)
	}
}

func TestGetPaymentNotFound(t *testing.T) {
	mux := newMux(&fakeService{getErr: service.ErrNotFound})

	rec := do(mux, "GET", "/payments/pay_missing", "")

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
	if msg := decode(t, rec)["error"]; msg != "payment not found" {
		t.Errorf("unexpected message: %v", msg)
	}
}

// ---------- POST /webhooks/gateway ----------

func TestGatewayWebhookSuccess(t *testing.T) {
	done := samplePayment()
	done.Status = payment.StatusSuccess
	fake := &fakeService{eventResult: done}
	mux := newMux(fake)

	rec := do(mux, "POST", "/webhooks/gateway",
		`{"event_id":" evt_1 ","type":"payment.captured","gateway_order_id":"order_1"}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)
	if body["id"] != "pay_abc123" || body["status"] != "SUCCESS" {
		t.Errorf("unexpected body: %v", body)
	}

	want := service.GatewayEventInput{EventID: "evt_1", Type: "payment.captured", GatewayOrderID: "order_1"}
	if fake.eventIn != want {
		t.Errorf("service got %+v, want %+v", fake.eventIn, want)
	}
}

func TestGatewayWebhookRejectsBadBody(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"empty body", ``},
		{"not JSON", `{bad`},
		{"unknown field", `{"event_id":"e","type":"payment.captured","gateway_order_id":"o","extra":1}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeService{}
			rec := do(newMux(fake), "POST", "/webhooks/gateway", tt.body)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
			}
			if fake.eventCalls != 0 {
				t.Errorf("service must not be called for a bad body")
			}
		})
	}
}

func TestGatewayWebhookMapsServiceErrors(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
	}{
		{"invalid input", fmt.Errorf("%w: unsupported event type", service.ErrInvalidInput), http.StatusBadRequest},
		{"unknown order", service.ErrNotFound, http.StatusNotFound},
		{"contradicting result", fmt.Errorf("%w: SUCCESS -> FAILED", payment.ErrInvalidTransition), http.StatusConflict},
		{"unexpected error", errors.New("db exploded"), http.StatusInternalServerError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeService{eventErr: tt.err}
			rec := do(newMux(fake), "POST", "/webhooks/gateway",
				`{"event_id":"e","type":"payment.captured","gateway_order_id":"o"}`)

			if rec.Code != tt.wantStatus {
				t.Fatalf("expected %d, got %d: %s", tt.wantStatus, rec.Code, rec.Body.String())
			}
			if msg, _ := decode(t, rec)["error"].(string); strings.Contains(msg, "db exploded") {
				t.Errorf("internal details leaked: %q", msg)
			}
		})
	}
}
