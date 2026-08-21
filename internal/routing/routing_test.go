package routing

import (
	"testing"
	"time"

	"marketpaket/internal/domain"
)

var (
	niluferMerkez = domain.Point{Lat: 40.2130, Lng: 28.9950}
	osmangaziMkz  = domain.Point{Lat: 40.1890, Lng: 29.0600}
)

func TestAnalyticPlausibility(t *testing.T) {
	p := NewAnalytic()
	straight := domain.HaversineM(niluferMerkez, osmangaziMkz)

	offPeak := time.Date(2026, 8, 24, 11, 0, 0, 0, domain.TR) // Monday 11:00
	peak := time.Date(2026, 8, 24, 18, 0, 0, 0, domain.TR)    // Monday 18:00

	legOff, err := p.Route(niluferMerkez, osmangaziMkz, offPeak)
	if err != nil {
		t.Fatal(err)
	}
	legPeak, err := p.Route(niluferMerkez, osmangaziMkz, peak)
	if err != nil {
		t.Fatal(err)
	}

	t.Logf("Nilufer->Osmangazi straight=%.0fm road=%.0fm", straight, legOff.DistanceM)
	t.Logf("  11:00 (x%.2f): %v", p.Traffic.At(offPeak), legOff.Duration.Round(time.Second))
	t.Logf("  18:00 (x%.2f): %v", p.Traffic.At(peak), legPeak.Duration.Round(time.Second))

	if legOff.DistanceM <= straight {
		t.Errorf("road distance %.0f must exceed straight line %.0f", legOff.DistanceM, straight)
	}
	if legPeak.Duration <= legOff.Duration {
		t.Error("peak travel must be slower than off-peak")
	}
	// An intra-Bursa hop of a few km should land in single-digit-to-30 minutes.
	// A wildly different figure means the speed or detour constant is wrong.
	if legOff.Duration < 5*time.Minute || legOff.Duration > 30*time.Minute {
		t.Errorf("implausible off-peak duration %v for %.1fkm", legOff.Duration, legOff.DistanceM/1000)
	}
}

func TestTrafficNeverBelowFreeFlow(t *testing.T) {
	tr := DefaultTraffic()
	for _, day := range []int{24, 29} { // Monday, Saturday
		for h := 0; h < 24; h++ {
			when := time.Date(2026, 8, day, h, 0, 0, 0, domain.TR)
			if m := tr.At(when); m < 1 {
				t.Errorf("%s: multiplier %.2f < 1", when.Format("Mon 15:04"), m)
			}
		}
	}
}

func TestTrafficPeaksWhereIntended(t *testing.T) {
	tr := DefaultTraffic()
	mon := func(h int) time.Time { return time.Date(2026, 8, 24, h, 0, 0, 0, domain.TR) }
	if !tr.Peak(mon(8)) {
		t.Error("08:00 weekday should be a peak")
	}
	if !tr.Peak(mon(18)) {
		t.Error("18:00 weekday should be a peak")
	}
	if tr.Peak(mon(11)) {
		t.Error("11:00 weekday should not be a peak")
	}
	if tr.Peak(mon(3)) {
		t.Error("03:00 should not be a peak")
	}
}

func TestCacheHitsWithinBucket(t *testing.T) {
	c := NewCache(NewAnalytic())
	base := time.Date(2026, 8, 24, 11, 0, 0, 0, domain.TR)

	// Same coords, same 15-minute bucket -> one miss then hits.
	for i := 0; i < 5; i++ {
		if _, err := c.Route(niluferMerkez, osmangaziMkz, base.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	h, m, _ := c.Stats()
	if m != 1 || h != 4 {
		t.Errorf("want 1 miss / 4 hits, got %d miss / %d hits", m, h)
	}

	// Crossing into the next bucket must miss: travel time changed.
	if _, err := c.Route(niluferMerkez, osmangaziMkz, base.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, m2, _ := c.Stats(); m2 != 2 {
		t.Errorf("want a miss in the next time bucket, got %d misses", m2)
	}
	t.Log(c)
}

func TestCacheCollapsesNearbyCoords(t *testing.T) {
	c := NewCache(NewAnalytic())
	base := time.Date(2026, 8, 24, 11, 0, 0, 0, domain.TR)
	// ~20m apart: same building block, should share an entry.
	near := domain.Point{Lat: niluferMerkez.Lat + 0.0002, Lng: niluferMerkez.Lng}
	c.Route(niluferMerkez, osmangaziMkz, base)
	c.Route(near, osmangaziMkz, base)
	if h, _, _ := c.Stats(); h != 1 {
		t.Errorf("want nearby origin to hit cache, got %d hits", h)
	}
}
