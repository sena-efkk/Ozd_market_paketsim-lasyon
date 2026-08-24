package domain

import (
	"testing"
	"time"
)

func testTour(t *testing.T, ids ...string) *Tour {
	t.Helper()
	return NewTour("T-1", "C-01", "BR-01", ids, time.Now())
}

func TestTourWalksEveryStopInOrder(t *testing.T) {
	tr := testTour(t, "O-1", "O-2", "O-3")
	if tr.Len() != 3 {
		t.Fatalf("Len() = %d, want 3", tr.Len())
	}

	for i, want := range []string{"O-1", "O-2", "O-3"} {
		if tr.Done() {
			t.Fatalf("stop %d: Done() is true before every stop was delivered", i)
		}
		got, ok := tr.CurrentOrderID()
		if !ok {
			t.Fatalf("stop %d: CurrentOrderID() not ok", i)
		}
		if got != want {
			t.Fatalf("stop %d: CurrentOrderID() = %q, want %q", i, got, want)
		}
		tr.Advance()
	}

	if !tr.Done() {
		t.Fatal("Done() is false after delivering every stop")
	}
	if _, ok := tr.CurrentOrderID(); ok {
		t.Fatal("CurrentOrderID() still ok on a finished tour")
	}
}

// A runner that ticks once more after the last delivery must not be able to
// walk Stop past the end: Done() has to stay a stable answer, not drift.
func TestTourAdvancePastEndIsInert(t *testing.T) {
	tr := testTour(t, "O-1")
	tr.Advance()
	stop := tr.Stop

	for i := 0; i < 5; i++ {
		tr.Advance()
	}
	if tr.Stop != stop {
		t.Fatalf("Stop moved from %d to %d by advancing a finished tour", stop, tr.Stop)
	}
	if !tr.Done() {
		t.Fatal("Done() became false after extra Advance calls")
	}
}

// The sealing guarantee: a tour must be immune to the caller mutating the slice
// it was built from. Without the copy in NewTour, candidate generation reusing
// one scratch slice across tours would silently rewrite tours already dispatched.
func TestTourIsSealedAgainstCallerMutation(t *testing.T) {
	src := []string{"O-1", "O-2"}
	tr := NewTour("T-1", "C-01", "BR-01", src, time.Now())

	src[0] = "O-HACKED"
	src[1] = "O-ALSO-HACKED"

	got, ok := tr.CurrentOrderID()
	if !ok || got != "O-1" {
		t.Fatalf("CurrentOrderID() = %q (ok=%v), want %q: the tour shares the caller's slice", got, ok, "O-1")
	}
	if tr.OrderIDs[1] != "O-2" {
		t.Fatalf("OrderIDs[1] = %q, want %q", tr.OrderIDs[1], "O-2")
	}
}

func TestTourRemaining(t *testing.T) {
	tr := testTour(t, "O-1", "O-2", "O-3")

	for _, want := range [][]string{
		{"O-1", "O-2", "O-3"},
		{"O-2", "O-3"},
		{"O-3"},
	} {
		got := tr.Remaining()
		if len(got) != len(want) {
			t.Fatalf("Remaining() = %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("Remaining() = %v, want %v", got, want)
			}
		}
		tr.Advance()
	}
	if got := tr.Remaining(); got != nil {
		t.Fatalf("Remaining() = %v on a finished tour, want nil", got)
	}
}

func TestTourStopIndexOf(t *testing.T) {
	tr := testTour(t, "O-1", "O-2", "O-3")

	for want, id := range []string{"O-1", "O-2", "O-3"} {
		got, ok := tr.StopIndexOf(id)
		if !ok {
			t.Fatalf("StopIndexOf(%q) not ok", id)
		}
		if got != want {
			t.Fatalf("StopIndexOf(%q) = %d, want %d", id, got, want)
		}
	}
	if _, ok := tr.StopIndexOf("O-NOPE"); ok {
		t.Fatal("StopIndexOf reported an order that is not on the tour")
	}
}

// StopIndexOf must not shift as the tour progresses -- it is a position in the
// sealed sequence, not an offset from the current stop. A report that says "this
// was stop 3 of 3" has to keep saying that after delivery.
func TestTourStopIndexIsAbsoluteNotRelative(t *testing.T) {
	tr := testTour(t, "O-1", "O-2", "O-3")
	tr.Advance()
	tr.Advance()

	got, ok := tr.StopIndexOf("O-3")
	if !ok || got != 2 {
		t.Fatalf("StopIndexOf(O-3) = %d (ok=%v) after two advances, want 2", got, ok)
	}
}

// An empty tour can only come from broken candidate generation, and a courier
// that rides out to pick up nothing would produce a run that completes and
// reports wrong numbers. It must fail loudly instead.
func TestNewTourRejectsEmptySequence(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("NewTour with no orders did not panic")
		}
	}()
	NewTour("T-1", "C-01", "BR-01", nil, time.Now())
}
