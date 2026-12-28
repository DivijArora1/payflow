package booking

import (
	"errors"
	"fmt"
)

// Status is the lifecycle state of a booking.
type Status string

const (
	StatusPendingPayment Status = "PENDING_PAYMENT"
	StatusConfirmed      Status = "CONFIRMED"
	StatusFailed         Status = "FAILED"
	StatusExpired        Status = "EXPIRED"
	StatusCancelled      Status = "CANCELLED"
)

var (
	// ErrInvalidTransition is returned when a status change is not allowed.
	ErrInvalidTransition = errors.New("invalid booking status transition")

	// ErrNotPayable is returned when someone tries to pay for a booking that
	// is not waiting for payment (already paid, expired, cancelled...).
	ErrNotPayable = errors.New("booking is not awaiting payment")
)

// allowed is the single source of truth for legal transitions.
var allowed = map[Status][]Status{
	StatusPendingPayment: {StatusConfirmed, StatusFailed, StatusExpired},
	StatusConfirmed:      {StatusCancelled},
	// FAILED, EXPIRED and CANCELLED are terminal: no entries.
}

// CanTransition reports whether moving from one status to another is legal.
func CanTransition(from, to Status) bool {
	for _, next := range allowed[from] {
		if next == to {
			return true
		}
	}
	return false
}

// Validate returns ErrInvalidTransition (wrapped with details) if the move is illegal.
func Validate(from, to Status) error {
	if !CanTransition(from, to) {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, from, to)
	}
	return nil
}

// IsTerminal reports whether no further transitions are possible.
func (s Status) IsTerminal() bool {
	return len(allowed[s]) == 0
}

// ReleasesSeats reports whether moving INTO this status gives the held seats
// back to the flight. A booking holds its seats from creation until it ends
// badly (FAILED, EXPIRED) or is cancelled. Because those statuses are terminal,
// the seats of one booking can be released at most once.
func (s Status) ReleasesSeats() bool {
	return s == StatusFailed || s == StatusExpired || s == StatusCancelled
}
