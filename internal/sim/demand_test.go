package sim

import (
	"encoding/json"
	"math/rand"
	"testing"
	"time"

	"marketpaket/internal/domain"
	"marketpaket/internal/store"
)

func loadSeed(t *testing.T) *store.Seed {
	t.Helper()
	s, err := store.LoadSeed("../../data")
	if err != nil {
		t.Fatalf("LoadSeed: %v", err)
	}
	return s
}

// stream generates n orders from a fresh generator at the given seed.
func stream(t *testing.T, s *store.Seed, seed int64, n int) []domain.Order {
	t.Helper()
	g := NewDemand(s, rand.New(rand.NewSource(seed)), 30, 45*time.Minute)
	now := domain.DefaultStart
	out := make([]domain.Order, 0, n)
	for i := 0; i < n; i++ {
		now = now.Add(g.NextInterval(now))
		out = append(out, g.Order(now))
	}
	return out
}

// TestDemandIsDeterministic is the load-bearing test of the whole project: if
// the same seed does not reproduce the same order stream, no policy comparison
// means anything.
func TestDemandIsDeterministic(t *testing.T) {
	s := loadSeed(t)
	a, _ := json.Marshal(stream(t, s, 42, 200))
	b, _ := json.Marshal(stream(t, s, 42, 200))
	if string(a) != string(b) {
		t.Fatal("same seed produced different order streams")
	}
	c, _ := json.Marshal(stream(t, s, 43, 200))
	if string(a) == string(c) {
		t.Fatal("different seeds produced identical streams; randomness is not wired in")
	}
	t.Logf("200 orders reproduce byte-identically (%d bytes)", len(a))
}

func TestBasketShapeIsPlausible(t *testing.T) {
	s := loadSeed(t)
	orders := stream(t, s, 7, 3000)

	var lines, units, chilled, frozen int
	minL, maxL := 1<<30, 0
	for _, o := range orders {
		lines += len(o.Lines)
		units += o.ItemCount()
		switch o.ColdTier() {
		case domain.ColdFrozen:
			frozen++
		case domain.ColdChilled:
			chilled++
		}
		if len(o.Lines) < minL {
			minL = len(o.Lines)
		}
		if len(o.Lines) > maxL {
			maxL = len(o.Lines)
		}
	}
	n := float64(len(orders))
	avgL, avgU := float64(lines)/n, float64(units)/n
	t.Logf("avg lines=%.1f avg units=%.1f (range %d..%d lines) chilled=%.0f%% frozen=%.0f%%",
		avgL, avgU, minL, maxL, float64(chilled)/n*100, float64(frozen)/n*100)

	if avgL < 5 || avgL > 20 {
		t.Errorf("avg lines %.1f outside plausible grocery range", avgL)
	}
	if avgU < avgL {
		t.Error("units must be at least lines")
	}
	// The frozen share drives the future cold-chain constraint. It must be a
	// real minority: near-zero and the constraint never fires, near-total and it
	// stops discriminating between orders.
	if frac := float64(frozen) / n; frac < 0.10 || frac > 0.60 {
		t.Errorf("frozen baskets at %.0f%%: outside the band where a cold-chain constraint is meaningful", frac*100)
	}
}

func TestArrivalRateFollowsProfile(t *testing.T) {
	s := loadSeed(t)
	g := NewDemand(s, rand.New(rand.NewSource(11)), 30, 45*time.Minute)

	// Measure mean interval at a trough (03:00) versus the peak (19:00).
	measure := func(hour int) time.Duration {
		when := time.Date(2026, 8, 24, hour, 0, 0, 0, domain.TR)
		var total time.Duration
		const n = 20000
		for i := 0; i < n; i++ {
			total += g.NextInterval(when)
		}
		return total / n
	}
	trough, peak := measure(3), measure(19)
	t.Logf("mean interval 03:00=%v  19:00=%v", trough.Round(time.Second), peak.Round(time.Second))
	if peak >= trough {
		t.Error("peak hour must have shorter intervals than the small hours")
	}
	// profile 1.90 at 19:00 vs base 30/h -> ~57/h -> ~63s mean interval.
	if peak < 40*time.Second || peak > 90*time.Second {
		t.Errorf("peak mean interval %v implausible for the configured rate", peak)
	}
}

func TestDestinationsFallInsideDemandZones(t *testing.T) {
	s := loadSeed(t)
	for i, o := range stream(t, s, 3, 1000) {
		inside := false
		for _, z := range s.Zones {
			// small tolerance for the flat-earth delta conversion
			if domain.HaversineM(z.Center, o.Dest) <= z.RadiusM*1.02 {
				inside = true
				break
			}
		}
		if !inside {
			t.Fatalf("order %d at %+v landed outside every demand zone", i, o.Dest)
		}
	}
}

func TestPromiseIsAlwaysInTheFuture(t *testing.T) {
	s := loadSeed(t)
	for _, o := range stream(t, s, 5, 500) {
		if !o.PromiseBy.After(o.PlacedAt) {
			t.Fatalf("order %s: promise %v not after placement %v", o.ID, o.PromiseBy, o.PlacedAt)
		}
	}
}

// TestNextSlotEndEmptySlotsPreservesPromiseWindow is the backward-compat
// anchor for the whole slots feature: with no slots configured (every
// existing scenario, including the regression-anchor tests), PromiseBy must
// be byte-identical to today's plain now+PromiseWindow offset.
func TestNextSlotEndEmptySlotsPreservesPromiseWindow(t *testing.T) {
	now := time.Date(2026, 8, 24, 13, 5, 0, 0, domain.TR)
	got := nextSlotEnd(now, 45*time.Minute, nil)
	want := now.Add(45 * time.Minute)
	if !got.Equal(want) {
		t.Fatalf("nextSlotEnd with no slots = %v, want %v (the untouched offset)", got, want)
	}
}

func TestNextSlotEndRoundsToCurrentWindow(t *testing.T) {
	slots := DefaultSlots()
	// 11:00 falls inside the 10:00-12:30 window.
	now := time.Date(2026, 8, 24, 11, 0, 0, 0, domain.TR)
	got := nextSlotEnd(now, 45*time.Minute, slots)
	want := time.Date(2026, 8, 24, 12, 30, 0, 0, domain.TR)
	if !got.Equal(want) {
		t.Fatalf("nextSlotEnd(11:00) = %v, want %v", got, want)
	}
}

func TestNextSlotEndRoundsToNextWindowInGap(t *testing.T) {
	slots := DefaultSlots()
	// 12:45 falls in the gap between the 10:00-12:30 and 13:00-15:30 windows.
	now := time.Date(2026, 8, 24, 12, 45, 0, 0, domain.TR)
	got := nextSlotEnd(now, 45*time.Minute, slots)
	want := time.Date(2026, 8, 24, 15, 30, 0, 0, domain.TR)
	if !got.Equal(want) {
		t.Fatalf("nextSlotEnd(12:45, in the gap) = %v, want %v (the NEXT window's end)", got, want)
	}
}

func TestNextSlotEndRollsToNextDay(t *testing.T) {
	slots := DefaultSlots()
	// 23:00 is after the last window (19:00-22:00) has already closed -- must
	// roll to tomorrow's first window, not stay stuck on today's.
	now := time.Date(2026, 8, 24, 23, 0, 0, 0, domain.TR)
	got := nextSlotEnd(now, 45*time.Minute, slots)
	want := time.Date(2026, 8, 25, 12, 30, 0, 0, domain.TR)
	if !got.Equal(want) {
		t.Fatalf("nextSlotEnd(23:00) = %v, want %v (tomorrow's first window)", got, want)
	}
}
