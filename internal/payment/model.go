package payment

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"
)

// Payment is the Go version of one row in the "payments" table.
// Amounts are in the smallest currency unit (paise for INR).
type Payment struct {
	ID             string
	ReferenceID    string // the caller's own ID, e.g. a booking_id
	Amount         int64
	Currency       string
	Status         Status
	GatewayOrderID string // empty until the gateway call succeeds
	CallbackURL    string // where we notify the caller; may be empty
	RefundedAmount int64
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Event is the Go version of one row in the "payment_events" ledger.
type Event struct {
	ID             int64
	PaymentID      string
	FromStatus     Status // empty for the very first event
	ToStatus       Status
	Source         string // SourceAPI, SourceWebhook or SourceSystem
	GatewayEventID string // only set for webhook events
	CreatedAt      time.Time
}

// Where a status change came from. Stored in the ledger.
const (
	SourceAPI     = "api"
	SourceWebhook = "webhook"
	SourceSystem  = "system"
)

// NewID returns a random ID such as "pay_3b7e90a1c2d4".
func NewID(prefix string) string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	return prefix + "_" + hex.EncodeToString(b)
}
