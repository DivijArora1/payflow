package payment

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
		{"created to pending", StatusCreated, StatusPending, true},
		{"created to failed", StatusCreated, StatusFailed, true},
		{"pending to success", StatusPending, StatusSuccess, true},
		{"pending to failed", StatusPending, StatusFailed, true},
		{"success to refunded", StatusSuccess, StatusRefunded, true},
		{"success to partially refunded", StatusSuccess, StatusPartiallyRefunded, true},
		{"partial to partial", StatusPartiallyRefunded, StatusPartiallyRefunded, true},
		{"partial to refunded", StatusPartiallyRefunded, StatusRefunded, true},

		// illegal moves
		{"success back to pending", StatusSuccess, StatusPending, false},
		{"success to failed", StatusSuccess, StatusFailed, false},
		{"failed to success", StatusFailed, StatusSuccess, false},
		{"refunded to success", StatusRefunded, StatusSuccess, false},
		{"created to success (skips pending)", StatusCreated, StatusSuccess, false},
		{"pending to refunded", StatusPending, StatusRefunded, false},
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
	err := Validate(StatusFailed, StatusSuccess)
	if !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("expected ErrInvalidTransition, got %v", err)
	}
	if err := Validate(StatusPending, StatusSuccess); err != nil {
		t.Fatalf("expected nil, got %v", err)
	}
}

func TestIsTerminal(t *testing.T) {
	for _, s := range []Status{StatusFailed, StatusRefunded} {
		if !s.IsTerminal() {
			t.Errorf("%s should be terminal", s)
		}
	}
	for _, s := range []Status{StatusCreated, StatusPending, StatusSuccess, StatusPartiallyRefunded} {
		if s.IsTerminal() {
			t.Errorf("%s should not be terminal", s)
		}
	}
}
