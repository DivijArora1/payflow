package payment

import (
	"errors"
	"fmt"
)

// Status is the lifecycle state of a payment.
type Status string

const (
	StatusCreated           Status = "CREATED"
	StatusPending           Status = "PENDING"
	StatusSuccess           Status = "SUCCESS"
	StatusFailed            Status = "FAILED"
	StatusPartiallyRefunded Status = "PARTIALLY_REFUNDED"
	StatusRefunded          Status = "REFUNDED"
)

// ErrInvalidTransition is returned when a status change is not allowed.
// Map it to HTTP 409 Conflict in the handler layer.
var ErrInvalidTransition = errors.New("invalid payment status transition")

// allowed is the single source of truth for legal transitions.
var allowed = map[Status][]Status{
	StatusCreated:           {StatusPending, StatusFailed}, //created can change to pending or failed
	StatusPending:           {StatusSuccess, StatusFailed},
	StatusSuccess:           {StatusPartiallyRefunded, StatusRefunded},
	StatusPartiallyRefunded: {StatusPartiallyRefunded, StatusRefunded}, // a second partial refund is legal
	// FAILED and REFUNDED are terminal: no entries.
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
