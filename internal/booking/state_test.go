package booking

import (
	"errors"
	"testing"
)

func TestCanTransition(t *testing.T) {
	tests := []struct {
		name string
		from Status
		to   Status
		want bool
	}{
		{"pending to confirmed", StatusPendingPayment, StatusConfirmed, true},
		{"pending to failed", StatusPendingPayment, StatusFailed, true},
		{"pending to expired", StatusPendingPayment, StatusExpired, true},
		{"confirmed to cancelled", StatusConfirmed, StatusCancelled, true},

		// illegal moves
		{"pending to cancelled", StatusPendingPayment, StatusCancelled, false},
		{"confirmed to failed", StatusConfirmed, StatusFailed, false},
		{"confirmed to expired", StatusConfirmed, StatusExpired, false},
		{"expired to confirmed", StatusExpired, StatusConfirmed, false},
		{"failed to confirmed", StatusFailed, StatusConfirmed, false},
		{"cancelled to confirmed", StatusCancelled, StatusConfirmed, false},
		{"expired to cancelled", StatusExpired, StatusCancelled, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CanTransition(tt.from, tt.to); got != tt.want {
				t.Errorf("CanTransition(%s, %s) = %v, want %v", tt.from, tt.to, got, tt.want)
			}
		})
	}
}

func TestValidateReturnsSentinelError(t *testing.T) {
	if err := Validate(StatusExpired, StatusConfirmed); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("expected ErrInvalidTransition, got %v", err)
	}
	if err := Validate(StatusPendingPayment, StatusConfirmed); err != nil {
		t.Fatalf("expected nil, got %v", err)
	}
}

func TestIsTerminal(t *testing.T) {
	for _, s := range []Status{StatusFailed, StatusExpired, StatusCancelled} {
		if !s.IsTerminal() {
			t.Errorf("%s should be terminal", s)
		}
	}
	for _, s := range []Status{StatusPendingPayment, StatusConfirmed} {
		if s.IsTerminal() {
			t.Errorf("%s should not be terminal", s)
		}
	}
}

func TestReleasesSeats(t *testing.T) {
	releasing := map[Status]bool{
		StatusFailed: true, StatusExpired: true, StatusCancelled: true,
		StatusPendingPayment: false, StatusConfirmed: false,
	}
	for s, want := range releasing {
		if got := s.ReleasesSeats(); got != want {
			t.Errorf("%s.ReleasesSeats() = %v, want %v", s, got, want)
		}
	}
}
