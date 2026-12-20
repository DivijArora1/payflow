package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync/atomic"
)

// MockGateway is a fake gateway. It never calls the network and returns
// made-up IDs, so tests and local development are fast and need no account.
type MockGateway struct {
	// runID is random for each MockGateway. Without it, the counter would
	// restart at 1 after every restart of the service and produce order IDs
	// that already exist in the database (gateway_order_id must be unique).
	runID   string
	counter atomic.Int64 // safely incremented even if several requests run at once

	// FailCreateOrder makes CreateOrder return an error, so we can test
	// what our code does when the gateway is down.
	FailCreateOrder bool
}

// NewMock creates a ready-to-use MockGateway.
func NewMock() *MockGateway {
	b := make([]byte, 3)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	return &MockGateway{runID: hex.EncodeToString(b)}
}

// CreateOrder pretends to create an order and returns a fake order ID.
func (m *MockGateway) CreateOrder(ctx context.Context, req CreateOrderRequest) (CreateOrderResponse, error) {
	if m.FailCreateOrder {
		return CreateOrderResponse{}, fmt.Errorf("%w: mock configured to fail", ErrGateway)
	}
	if req.Amount <= 0 {
		return CreateOrderResponse{}, fmt.Errorf("%w: amount must be positive", ErrGateway)
	}

	n := m.counter.Add(1)
	return CreateOrderResponse{OrderID: fmt.Sprintf("order_mock_%s_%04d", m.runID, n)}, nil
}

// Refund pretends to refund a payment and returns a fake refund ID.
func (m *MockGateway) Refund(ctx context.Context, req RefundRequest) (RefundResponse, error) {
	if req.GatewayOrderID == "" {
		return RefundResponse{}, fmt.Errorf("%w: order ID is required", ErrGateway)
	}
	if req.Amount <= 0 {
		return RefundResponse{}, fmt.Errorf("%w: amount must be positive", ErrGateway)
	}

	n := m.counter.Add(1)
	return RefundResponse{RefundID: fmt.Sprintf("rfnd_mock_%s_%04d", m.runID, n)}, nil
}

// Compile-time check: if MockGateway ever stops matching the Gateway
// interface, the build fails right here with a clear error.
var _ Gateway = (*MockGateway)(nil)
