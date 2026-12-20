package gateway

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestMockCreateOrder(t *testing.T) {
	// Use the interface type, the same way the rest of the app will.
	var g Gateway = NewMock()

	resp, err := g.CreateOrder(context.Background(), CreateOrderRequest{
		Amount:   500000,
		Currency: "INR",
		Receipt:  "pay_123",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(resp.OrderID, "order_mock_") {
		t.Errorf("unexpected order ID: %q", resp.OrderID)
	}
}

func TestMockCreateOrderReturnsUniqueIDs(t *testing.T) {
	g := NewMock()
	req := CreateOrderRequest{Amount: 100, Currency: "INR", Receipt: "pay_1"}

	first, _ := g.CreateOrder(context.Background(), req)
	second, _ := g.CreateOrder(context.Background(), req)

	if first.OrderID == second.OrderID {
		t.Errorf("expected different IDs, got %q twice", first.OrderID)
	}
}

func TestMockCreateOrderRejectsBadAmount(t *testing.T) {
	g := NewMock()

	_, err := g.CreateOrder(context.Background(), CreateOrderRequest{Amount: 0, Currency: "INR"})
	if !errors.Is(err, ErrGateway) {
		t.Fatalf("expected ErrGateway, got %v", err)
	}
}

func TestMockCreateOrderCanBeToldToFail(t *testing.T) {
	g := NewMock()
	g.FailCreateOrder = true

	_, err := g.CreateOrder(context.Background(), CreateOrderRequest{Amount: 100, Currency: "INR"})
	if !errors.Is(err, ErrGateway) {
		t.Fatalf("expected ErrGateway, got %v", err)
	}
}

func TestMockRefund(t *testing.T) {
	g := NewMock()

	resp, err := g.Refund(context.Background(), RefundRequest{
		GatewayOrderID: "order_mock_000001",
		Amount:         500000,
		Reason:         "booking cancelled",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(resp.RefundID, "rfnd_mock_") {
		t.Errorf("unexpected refund ID: %q", resp.RefundID)
	}
}

func TestMockRefundRequiresOrderID(t *testing.T) {
	g := NewMock()

	_, err := g.Refund(context.Background(), RefundRequest{Amount: 100})
	if !errors.Is(err, ErrGateway) {
		t.Fatalf("expected ErrGateway, got %v", err)
	}
}

// Two MockGateway instances (like two runs of the service) must not
// produce the same order ID, or the database's UNIQUE rule would reject it.
func TestMockIDsAreUniqueAcrossInstances(t *testing.T) {
	req := CreateOrderRequest{Amount: 100, Currency: "INR", Receipt: "pay_1"}

	a, _ := NewMock().CreateOrder(context.Background(), req)
	b, _ := NewMock().CreateOrder(context.Background(), req)

	if a.OrderID == b.OrderID {
		t.Errorf("expected different IDs across instances, got %q twice", a.OrderID)
	}
}
