package booking

import (
	"strings"
	"testing"
)

func TestNewID(t *testing.T) {
	id := NewID("bk")
	if !strings.HasPrefix(id, "bk_") || len(id) != len("bk_")+12 {
		t.Errorf("unexpected ID: %q", id)
	}
	if NewID("bk") == NewID("bk") {
		t.Error("two IDs should differ")
	}
}

func TestNewPNR(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		pnr := NewPNR()
		if len(pnr) != PNRLength {
			t.Fatalf("PNR %q should be %d characters", pnr, PNRLength)
		}
		for _, c := range pnr {
			if !strings.ContainsRune(pnrAlphabet, c) {
				t.Fatalf("PNR %q contains %q, which is not in the alphabet", pnr, c)
			}
		}
		seen[pnr] = true
	}
	// 32^6 is about a billion, so 1000 random PNRs should virtually never collide.
	if len(seen) < 995 {
		t.Errorf("too many repeats: only %d distinct PNRs out of 1000", len(seen))
	}
}
