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
	HandleGatewayEvent(ctx context.Context, in service.GatewayEventInput) (*payment.Payment, error)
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
	mux.HandleFunc("POST /webhooks/gateway", h.gatewayWebhook)
}

// ---------- JSON shapes ----------

// createPaymentRequest is the JSON body the caller sends.
type createPaymentRequest struct {
	Amount      int64  `json:"amount"` // in paise
	Currency    string `json:"currency"`
	ReferenceID string `json:"reference_id"`
	CallbackURL string `json:"callback_url"`
}

// gatewayEventRequest is the (fake) webhook body. In Week 4 the real Razorpay
// payload, which looks different, gets translated into this same shape.
type gatewayEventRequest struct {
	EventID        string `json:"event_id"`
	Type           string `json:"type"`
	GatewayOrderID string `json:"gateway_order_id"`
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
	var req createPaymentRequest
	if !decodeJSON(w, r, &req) {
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

// POST /webhooks/gateway
//
// WARNING: this version trusts every caller. Anyone who can reach this URL could
// mark a payment as paid. Signature verification is added in Week 3; do not
// expose this endpoint to the internet before then.
func (h *Handler) gatewayWebhook(w http.ResponseWriter, r *http.Request) {
	var req gatewayEventRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	p, err := h.svc.HandleGatewayEvent(r.Context(), service.GatewayEventInput{
		EventID:        strings.TrimSpace(req.EventID),
		Type:           strings.TrimSpace(req.Type),
		GatewayOrderID: strings.TrimSpace(req.GatewayOrderID),
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}

	// Any 2xx tells a gateway "received, stop retrying".
	writeJSON(w, http.StatusOK, toResponse(p))
}

// ---------- helpers ----------

// decodeJSON reads the request body into dst. It refuses huge bodies and
// unknown fields (so a typo like "ammount" is an error, not silently ignored).
// If it fails it writes a 400 response itself and returns false.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return false
	}
	return true
}

// writeServiceError turns a service error into the right HTTP status code.
func writeServiceError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, service.ErrNotFound):
		writeError(w, http.StatusNotFound, "payment not found")
	case errors.Is(err, payment.ErrInvalidTransition):
		writeError(w, http.StatusConflict, err.Error())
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
