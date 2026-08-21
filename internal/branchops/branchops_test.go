package branchops

import (
	"testing"
	"time"

	"marketpaket/internal/domain"
)

func at(h, m int) time.Time { return time.Date(2026, 8, 24, h, m, 0, 0, domain.TR) }

// testBasePrep is a representative branch fixed-overhead used across these
// tests, matching what used to be the single global PickingModel.BaseSec before
// it moved to domain.Branch.BasePrepTime.
const testBasePrep = 3 * time.Minute

func TestPickingDurationIsPlausible(t *testing.T) {
	m := DefaultPickingModel()
	cases := []struct {
		name        string
		lines, unit int
		tier        domain.ColdTier
		lo, hi      time.Duration
	}{
		{"tiny 3-line basket", 3, 3, domain.ColdNone, 3 * time.Minute, 6 * time.Minute},
		{"typical 18-line/35-unit", 18, 35, domain.ColdNone, 8 * time.Minute, 15 * time.Minute},
		{"typical, chilled", 18, 35, domain.ColdChilled, 8 * time.Minute, 16 * time.Minute},
		{"typical, frozen", 18, 35, domain.ColdFrozen, 9 * time.Minute, 17 * time.Minute},
		{"big 40-line/80-unit", 40, 80, domain.ColdNone, 15 * time.Minute, 30 * time.Minute},
	}
	for _, c := range cases {
		got := m.Duration(testBasePrep, c.lines, c.unit, c.tier)
		t.Logf("%-26s -> %v", c.name, got.Round(time.Second))
		if got < c.lo || got > c.hi {
			t.Errorf("%s: %v outside plausible [%v, %v]", c.name, got, c.lo, c.hi)
		}
	}
}

func TestPickingRepeatUnitsCostLessThanNewLines(t *testing.T) {
	m := DefaultPickingModel()
	// 10 units across 10 lines must cost more than 10 units across 2 lines:
	// walking to ten shelves beats grabbing five of two things.
	spread := m.Duration(testBasePrep, 10, 10, domain.ColdNone)
	stacked := m.Duration(testBasePrep, 2, 10, domain.ColdNone)
	t.Logf("10 units/10 lines=%v  10 units/2 lines=%v", spread.Round(time.Second), stacked.Round(time.Second))
	if spread <= stacked {
		t.Error("many lines must cost more than many units of few lines")
	}
}

// TestFrozenCostsMoreThanChilled pins the tier ordering the cold-chain
// constraint will later rely on.
func TestColdTiersAreOrdered(t *testing.T) {
	m := DefaultPickingModel()
	none := m.Duration(testBasePrep, 12, 20, domain.ColdNone)
	chilled := m.Duration(testBasePrep, 12, 20, domain.ColdChilled)
	frozen := m.Duration(testBasePrep, 12, 20, domain.ColdFrozen)
	t.Logf("none=%v chilled=%v frozen=%v", none.Round(time.Second), chilled.Round(time.Second), frozen.Round(time.Second))
	if !(none < chilled && chilled < frozen) {
		t.Error("want none < chilled < frozen picking time")
	}
}

func TestQueueNoWaitWhilePickersFree(t *testing.T) {
	q := NewQueue(3)
	now := at(10, 0)
	for i := 0; i < 3; i++ {
		if w := q.Wait(now); w != 0 {
			t.Fatalf("basket %d: want no wait with a free picker, got %v", i, w)
		}
		q.Reserve(now, 10*time.Minute)
	}
	if q.Busy(now) != 3 {
		t.Errorf("want 3 busy, got %d", q.Busy(now))
	}
	if q.Depth(now) != 0 {
		t.Errorf("want depth 0, got %d", q.Depth(now))
	}
}

// TestQueueBacklogDoesNotDoubleBookASlot is the regression test for the bug
// where Wait looked at the earliest completion regardless of how many baskets
// were already queued, handing a new arrival a slot another basket had claimed.
func TestQueueBacklogDoesNotDoubleBookASlot(t *testing.T) {
	q := NewQueue(2)
	now := at(10, 0)

	// Fill both pickers: completions at 10:10 and 10:20.
	q.Reserve(now, 10*time.Minute)
	q.Reserve(now, 20*time.Minute)

	// Third basket queues behind the 10:10 completion.
	if w := q.Wait(now); w != 10*time.Minute {
		t.Fatalf("3rd basket: want 10m wait, got %v", w)
	}
	q.Reserve(now, 5*time.Minute) // starts 10:10, done 10:15

	// Fourth basket cannot also claim the 10:10 slot. Committed completions are
	// 10:10, 10:15, 10:20; with 2 pickers it starts at the 2nd-from-last, 10:15.
	got := q.Wait(now)
	if got != 15*time.Minute {
		t.Errorf("4th basket: want 15m wait (slot after 10:15), got %v", got)
	}
	if q.Depth(now) != 1 {
		t.Errorf("want depth 1 before the 4th is reserved, got %d", q.Depth(now))
	}
}

func TestQueueReleasesFinishedBaskets(t *testing.T) {
	q := NewQueue(2)
	start := at(10, 0)
	q.Reserve(start, 10*time.Minute) // done 10:10
	q.Reserve(start, 10*time.Minute) // done 10:10

	if q.Wait(start) == 0 {
		t.Error("both pickers busy: want a wait")
	}
	later := at(10, 11)
	if w := q.Wait(later); w != 0 {
		t.Errorf("after completion: want no wait, got %v", w)
	}
	if q.Committed(later) != 0 {
		t.Errorf("want queue drained, got %d committed", q.Committed(later))
	}
}

func TestQueueUtilisationNeverExceedsOne(t *testing.T) {
	q := NewQueue(2)
	now := at(10, 0)
	for i := 0; i < 8; i++ { // heavy backlog
		q.Reserve(now, 10*time.Minute)
	}
	if u := q.Utilisation(now); u != 1.0 {
		t.Errorf("want saturated utilisation 1.0, got %.2f", u)
	}
	if q.Depth(now) != 6 {
		t.Errorf("want depth 6, got %d", q.Depth(now))
	}
	t.Logf("8 baskets / 2 pickers: busy=%d depth=%d util=%.0f%%",
		q.Busy(now), q.Depth(now), q.Utilisation(now)*100)
}

// TestQueueWaitGrowsMonotonically pins the property the optimizer relies on:
// a more loaded branch must never look cheaper than a less loaded one.
func TestQueueWaitGrowsMonotonically(t *testing.T) {
	q := NewQueue(3)
	now := at(10, 0)
	prev := time.Duration(-1)
	for i := 0; i < 12; i++ {
		w := q.Wait(now)
		if w < prev {
			t.Fatalf("basket %d: wait shrank from %v to %v as load grew", i, prev, w)
		}
		prev = w
		q.Reserve(now, 12*time.Minute)
	}
	t.Logf("wait after 12 baskets on 3 pickers: %v", prev.Round(time.Second))
}
