// Package payflowclient is how the booking app talks to PayFlow over HTTP.
// It is deliberately separate: the booking app never touches PayFlow's database
// or imports PayFlow's internals, exactly like any other app using the service.
package payflowclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var (
	// ErrUnavailable means we could not get a usable answer from PayFlow:
	// it is down, too slow, or failed on its side (HTTP 5xx). We do NOT know
	// whether PayFlow acted on the request, so the caller must be careful about retrying.
	ErrUnavailable = errors.New("payflow unavailable")

	// ErrRejected means PayFlow understood the request and refused it (HTTP 4xx).
	// That points to a bug or misconfiguration on our side.
	ErrRejected = errors.New("payflow rejected the request")

	// ErrNotFound means PayFlow has no payment with that ID (GetPayment only).
	ErrNotFound = errors.New("payment not found")
)

// Client calls PayFlow's HTTP API.
type Client struct {
	baseURL string
	http    *http.Client
}

// New creates a Client. The timeout limits every call, so a slow PayFlow
// can never make the booking app hang.
func New(baseURL string, timeout time.Duration) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{Timeout: timeout},
	}
}

// CreatePaymentRequest is the body of PayFlow's POST /payments.
type CreatePaymentRequest struct {
	Amount      int64  `json:"amount"` // in paise
	Currency    string `json:"currency"`
	ReferenceID string `json:"reference_id"`
	CallbackURL string `json:"callback_url,omitempty"`
}

// Payment is the part of PayFlow's response that the booking app cares about.
// Fields we do not list are ignored.
type Payment struct {
	ID             string `json:"id"`
	ReferenceID    string `json:"reference_id"`
	Amount         int64  `json:"amount"`
	Currency       string `json:"currency"`
	Status         string `json:"status"`
	GatewayOrderID string `json:"gateway_order_id"`
	RefundedAmount int64  `json:"refunded_amount"`
}

// CreatePayment asks PayFlow to start a payment.
//
// idempotencyKey is sent as the Idempotency-Key header. PayFlow does not use it
// yet (that arrives in Week 3), but sending it from day one means retries will
// become safe without changing this code.
func (c *Client) CreatePayment(ctx context.Context, req CreatePaymentRequest, idempotencyKey string) (*Payment, error) {
	var out Payment
	err := c.do(ctx, http.MethodPost, "/payments", idempotencyKey, req, &out)
	if errors.Is(err, ErrNotFound) {
		// A 404 on POST /payments means the URL is wrong, not that a payment is missing.
		return nil, fmt.Errorf("%w: endpoint not found, check the PayFlow URL", ErrRejected)
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// GetPayment fetches a payment by PayFlow's payment ID.
func (c *Client) GetPayment(ctx context.Context, id string) (*Payment, error) {
	var out Payment
	if err := c.do(ctx, http.MethodGet, "/payments/"+url.PathEscape(id), "", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// do sends one request and turns the outcome into one of our error kinds.
func (c *Client) do(ctx context.Context, method, path, idempotencyKey string, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		body = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		// Connection refused, DNS failure, timeout, cancelled context...
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("%w: reading response: %w", ErrUnavailable, err)
	}

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("%w: unreadable response: %v", ErrUnavailable, err)
		}
		return nil
	case resp.StatusCode == http.StatusNotFound:
		return ErrNotFound
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		return fmt.Errorf("%w: %s", ErrRejected, errorMessage(data, resp.StatusCode))
	default:
		return fmt.Errorf("%w: status %d", ErrUnavailable, resp.StatusCode)
	}
}

// errorMessage pulls the "error" text out of PayFlow's {"error": "..."} body.
func errorMessage(data []byte, status int) string {
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(data, &body); err == nil && body.Error != "" {
		return body.Error
	}
	return http.StatusText(status)
}
