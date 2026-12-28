package payflowclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// seen is what the fake PayFlow server recorded about one request.
type seen struct {
	method, path, contentType, idempotencyKey string
	body                                      CreatePaymentRequest
}

const paymentJSON = `{"id":"pay_1","reference_id":"bk_1","amount":500000,"currency":"INR",
"status":"PENDING","gateway_order_id":"order_1","refunded_amount":0,"created_at":"2026-12-01T08:30:00Z"}`

func TestCreatePaymentSendsTheRightRequestAndReadsTheAnswer(t *testing.T) {
	got := make(chan seen, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := seen{
			method:         r.Method,
			path:           r.URL.Path,
			contentType:    r.Header.Get("Content-Type"),
			idempotencyKey: r.Header.Get("Idempotency-Key"),
		}
		_ = json.NewDecoder(r.Body).Decode(&s.body)
		got <- s

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(paymentJSON))
	}))
	defer srv.Close()

	c := New(srv.URL+"/", 2*time.Second) // trailing slash must be tolerated
	p, err := c.CreatePayment(context.Background(), CreatePaymentRequest{
		Amount:      500000,
		Currency:    "INR",
		ReferenceID: "bk_1",
		CallbackURL: "http://localhost:8081/webhooks/payment",
	}, "bk_1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if p.ID != "pay_1" || p.Status != "PENDING" || p.GatewayOrderID != "order_1" || p.Amount != 500000 {
		t.Errorf("unexpected payment: %+v", p)
	}

	s := <-got
	if s.method != "POST" || s.path != "/payments" {
		t.Errorf("wrong request line: %s %s", s.method, s.path)
	}
	if s.contentType != "application/json" || s.idempotencyKey != "bk_1" {
		t.Errorf("wrong headers: %+v", s)
	}
	want := CreatePaymentRequest{
		Amount: 500000, Currency: "INR", ReferenceID: "bk_1", CallbackURL: "http://localhost:8081/webhooks/payment",
	}
	if s.body != want {
		t.Errorf("PayFlow received %+v, want %+v", s.body, want)
	}
}

func TestCreatePaymentWhenPayFlowRejects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid input: amount must be greater than 0"}`))
	}))
	defer srv.Close()

	_, err := New(srv.URL, time.Second).CreatePayment(context.Background(), CreatePaymentRequest{}, "k")
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("expected ErrRejected, got %v", err)
	}
	if errors.Is(err, ErrUnavailable) {
		t.Errorf("a 400 is not an availability problem: %v", err)
	}
	if msg := err.Error(); !strings.Contains(msg, "amount must be greater than 0") {
		t.Errorf("PayFlow's message should be kept, got %q", msg)
	}
}

func TestCreatePaymentWrongURLIsRejectedNotNotFound(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()

	_, err := New(srv.URL, time.Second).CreatePayment(context.Background(), CreatePaymentRequest{}, "k")
	if !errors.Is(err, ErrRejected) || errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrRejected (and not ErrNotFound), got %v", err)
	}
}

func TestCreatePaymentWhenPayFlowFails(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
		}))

		_, err := New(srv.URL, time.Second).CreatePayment(context.Background(), CreatePaymentRequest{}, "k")
		srv.Close()

		if !errors.Is(err, ErrUnavailable) {
			t.Errorf("status %d: expected ErrUnavailable, got %v", status, err)
		}
		if errors.Is(err, ErrRejected) {
			t.Errorf("status %d: must not be reported as a rejection", status)
		}
	}
}

func TestCreatePaymentWhenPayFlowIsDown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // nothing is listening any more

	_, err := New(url, time.Second).CreatePayment(context.Background(), CreatePaymentRequest{}, "k")
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable, got %v", err)
	}
}

func TestCreatePaymentTimesOut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond) // much slower than the client's patience
	}))
	defer srv.Close()

	start := time.Now()
	_, err := New(srv.URL, 50*time.Millisecond).CreatePayment(context.Background(), CreatePaymentRequest{}, "k")

	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Errorf("the client should give up quickly, but took %v", elapsed)
	}
}

func TestCreatePaymentWithGarbageAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("this is not json"))
	}))
	defer srv.Close()

	_, err := New(srv.URL, time.Second).CreatePayment(context.Background(), CreatePaymentRequest{}, "k")
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable, got %v", err)
	}
}

func TestGetPayment(t *testing.T) {
	got := make(chan seen, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- seen{method: r.Method, path: r.URL.Path}
		if r.URL.Path != "/payments/pay_1" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(paymentJSON))
	}))
	defer srv.Close()
	c := New(srv.URL, time.Second)

	p, err := c.GetPayment(context.Background(), "pay_1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s := <-got; s.method != "GET" || s.path != "/payments/pay_1" {
		t.Errorf("wrong request: %+v", s)
	}
	if p.ID != "pay_1" || p.Status != "PENDING" {
		t.Errorf("unexpected payment: %+v", p)
	}

	if _, err := c.GetPayment(context.Background(), "pay_missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}
