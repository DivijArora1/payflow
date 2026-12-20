// Package api is the HTTP layer. It reads requests, calls the service,
// and writes JSON responses. It contains no business rules.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"payflow/internal/payment"
	"payflow/internal/service"
)

// PaymentService is what the handlers need from the service layer.
// The real *service.Service satisfies it, and tests use a fake.
type PaymentService interface {
	CreatePayment(ctx context.Context, in service.CreatePaymentInput) (*payment.Payment, error)
	GetPayment(ctx context.Context, id string) (*payment.Payment, error)
}

var _ PaymentService = (*service.Service)(nil)

// Handler holds the HTTP endpoints.
type Handler struct {
	svc PaymentService
}

// New creates a Handler.
func New(svc PaymentService) *Handler {
	return &Handler{svc: svc}
}

// Routes registers the endpoints on the given router.
func (h *Handler) Routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /payments", h.createPayment)
	mux.HandleFunc("GET /payments/{id}", h.getPayment)
}

// ---------- JSON shapes ----------

// createPaymentRequest is the JSON body the caller sends.
type createPaymentRequest struct {
	Amount      int64  `json:"amount"` // in paise
	Currency    string `json:"currency"`
	ReferenceID string `json:"reference_id"`
	CallbackURL string `json:"callback_url"`
}

// paymentResponse is the JSON we send back.
type paymentResponse struct {
	ID             string    `json:"id"`
	ReferenceID    string    `json:"reference_id"`
	Amount         int64     `json:"amount"`
	Currency       string    `json:"currency"`
	Status         string    `json:"status"`
	GatewayOrderID string    `json:"gateway_order_id,omitempty"`
	CallbackURL    string    `json:"callback_url,omitempty"`
	RefundedAmount int64     `json:"refunded_amount"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

func toResponse(p *payment.Payment) paymentResponse {
	return paymentResponse{
		ID:             p.ID,
		ReferenceID:    p.ReferenceID,
		Amount:         p.Amount,
		Currency:       p.Currency,
		Status:         string(p.Status),
		GatewayOrderID: p.GatewayOrderID,
		CallbackURL:    p.CallbackURL,
		RefundedAmount: p.RefundedAmount,
		CreatedAt:      p.CreatedAt,
		UpdatedAt:      p.UpdatedAt,
	}
}

// ---------- handlers ----------

// POST /payments
func (h *Handler) createPayment(w http.ResponseWriter, r *http.Request) {
	// Refuse absurdly large bodies, then read the JSON strictly:
	// unknown fields (like a typo "ammount") are an error, not silently ignored.
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	var req createPaymentRequest
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}

	p, err := h.svc.CreatePayment(r.Context(), service.CreatePaymentInput{
		Amount:      req.Amount,
		Currency:    strings.ToUpper(strings.TrimSpace(req.Currency)),
		ReferenceID: strings.TrimSpace(req.ReferenceID),
		CallbackURL: strings.TrimSpace(req.CallbackURL),
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, toResponse(p))
}

// GET /payments/{id}
func (h *Handler) getPayment(w http.ResponseWriter, r *http.Request) {
	p, err := h.svc.GetPayment(r.Context(), r.PathValue("id"))
	if err != nil {
		writeServiceError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, toResponse(p))
}

// ---------- helpers ----------

// writeServiceError turns a service error into the right HTTP status code.
func writeServiceError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, service.ErrNotFound):
		writeError(w, http.StatusNotFound, "payment not found")
	case errors.Is(err, service.ErrGatewayFailed):
		log.Printf("gateway error: %v", err)
		writeError(w, http.StatusBadGateway, "payment gateway unavailable")
	default:
		// Never show internal details to the caller; log them for ourselves.
		log.Printf("internal error: %v", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("write response: %v", err)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
