// Package booking holds the data shapes and rules of the mock booking app.
// It knows nothing about the database or HTTP.
package booking

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"
)

// Flight is one row of the "flights" table. Prices are in paise.
type Flight struct {
	ID             string // e.g. "PF-101"
	Origin         string
	Destination    string
	DepartureTime  time.Time
	Price          int64 // per seat, in paise
	SeatsTotal     int
	SeatsAvailable int
}

// Booking is one row of the "bookings" table.
type Booking struct {
	ID             string
	FlightID       string
	PassengerName  string
	PassengerEmail string
	Seats          int
	Amount         int64 // total in paise, calculated by the server
	Status         Status
	PaymentID      string // PayFlow's payment ID; empty until payment starts
	GatewayOrderID string // the gateway's order ID; empty until payment starts
	PNR            string // ticket number; empty until CONFIRMED
	ExpiresAt      time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// NewID returns a random ID such as "bk_9f2a41c0d3e5".
func NewID(prefix string) string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	return prefix + "_" + hex.EncodeToString(b)
}

// pnrAlphabet has 32 characters and leaves out the easily confused 0, O, 1, I.
// Because 256 divides evenly by 32, every character is equally likely.
const pnrAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// PNRLength is the length of a ticket number.
const PNRLength = 6

// NewPNR returns a random 6-character ticket number such as "K7M2QX".
func NewPNR() string {
	b := make([]byte, PNRLength)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	for i := range b {
		b[i] = pnrAlphabet[int(b[i])%len(pnrAlphabet)]
	}
	return string(b)
}
