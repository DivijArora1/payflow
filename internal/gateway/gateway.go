// Package gateway defines what PayFlow needs from a payment gateway
// (Razorpay, Stripe, or a fake one for tests).
package gateway

import (
	"context"
	"errors"
)

// ErrGateway is wrapped by every error that comes from a gateway.
// Callers can check for it with errors.Is(err, gateway.ErrGateway).
var ErrGateway = errors.New("gateway error")

// CreateOrderRequest is what we send to the gateway to start a payment.
type CreateOrderRequest struct {
	Amount   int64  // in the smallest currency unit (paise for INR)
	Currency string // e.g. "INR"
	Receipt  string // our own payment ID, so the gateway can echo it back
}

// CreateOrderResponse is what the gateway returns.
type CreateOrderResponse struct {
	OrderID string // the gateway's ID for this order, e.g. "order_Nxxxx"
}

// RefundRequest asks the gateway to return money for a payment.
type RefundRequest struct {
	GatewayOrderID string
	Amount         int64 // in the smallest currency unit
	Reason         string
}

// RefundResponse is what the gateway returns for a refund.
type RefundResponse struct {
	RefundID string
}

// Gateway is the "job description" for any payment gateway.
// Any type that has these two methods counts as a Gateway.
type Gateway interface {
	CreateOrder(ctx context.Context, req CreateOrderRequest) (CreateOrderResponse, error)
	Refund(ctx context.Context, req RefundRequest) (RefundResponse, error)
}

// context.Context carries request-level information such as cancellation, deadlines, and tracing values. It lets the gateway implementation stop or cancel work.
