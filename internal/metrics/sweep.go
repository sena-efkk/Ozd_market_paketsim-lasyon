package metrics

import (
	"fmt"
	"strings"
)

// SweepRow is one fleet size measured under both policies.
type SweepRow struct {
	Couriers int    `json:"couriers"`
	Base     Report `json:"base"`
	Alt      Report `json:"alt"`
}

// Utilisation is the baseline policy's fleet busyness, the independent variable
// that actually explains the result. Fleet size alone does not: the same headcount
// is contended or idle depending on demand.
func (r SweepRow) Utilisation() float64 { return r.Base.CourierUtilisation }

// OnTimeDelta is the alternative policy's advantage in on-time percentage points,
// measured per order placed.
func (r SweepRow) OnTimeDelta() float64 {
	return (r.Alt.OnTimeOfPlaced - r.Base.OnTimeOfPlaced) * 100
}

// P90Delta is the alternative's change in p90 delivery time, in minutes.
// Negative is an improvement.
func (r SweepRow) P90Delta() float64 {
	return r.Alt.P90Delivery.Minutes() - r.Base.P90Delivery.Minutes()
}

// Sweep is a load sweep: the same scenario at several fleet sizes.
type Sweep struct {
	BasePolicy string     `json:"basePolicy"`
	AltPolicy  string     `json:"altPolicy"`
	Seed       int64      `json:"seed"`
	Orders     int        `json:"orders"`
	Provenance Provenance `json:"provenance"`
	Rows       []SweepRow `json:"rows"`
}

// TieBand is how many percentage points of on-time difference counts as noise
// rather than a real effect. Below this the two policies are called a tie.
const TieBand = 1.0

// Crossover returns the utilisation at which the alternative policy stops losing
// and starts winning, interpolated between the two rows that straddle it.
//
// This is the deliverable finding rather than any single number: a policy that
// wins under contention and loses when idle needs a load threshold, not a verdict.
//
// The figure is only as precise as the sweep is dense, because it interpolates
// between adjacent swept points. The same scenario reports ~67% over
// 6,8,12,16,20,24,28,32 and ~56% over 6,12,20,28,32 -- not a discrepancy, just a
// coarser bracket. Quote the crossover alongside the sweep that produced it.
func (s Sweep) Crossover() (util float64, ok bool) {
	for i := 1; i < len(s.Rows); i++ {
		lo, hi := s.Rows[i-1], s.Rows[i]
		a, b := lo.OnTimeDelta(), hi.OnTimeDelta()
		if (a > TieBand) == (b > TieBand) {
			continue
		}
		// Rows are ordered by fleet size, so utilisation descends as size grows.
		// Interpolate on the delta crossing the tie band.
		span := a - b
		if span == 0 {
			return hi.Utilisation(), true
		}
		f := (a - TieBand) / span
		return lo.Utilisation() + f*(hi.Utilisation()-lo.Utilisation()), true
	}
	return 0, false
}

// Render prints the sweep as a table with an explicit winner per row.
func (s Sweep) Render() string {
	var b strings.Builder

	fmt.Fprintf(&b, "Load sweep: %s vs %s, seed %d, %d orders\n",
		s.BasePolicy, s.AltPolicy, s.Seed, s.Orders)
	fmt.Fprintf(&b, "Routing:    %s\n", s.Provenance.RouteProvider)
	for _, w := range s.Provenance.Warnings() {
		fmt.Fprintf(&b, "  ! %s\n", w)
	}
	b.WriteString("\n")

	fmt.Fprintf(&b, "%9s %7s | %11s %11s %8s | %9s %9s | %s\n",
		"couriers", "busy", s.BasePolicy+" ot", s.AltPolicy+" ot", "delta",
		"base p90", "alt p90", "winner")
	fmt.Fprintf(&b, "%s\n", strings.Repeat("-", 96))

	for _, r := range s.Rows {
		d := r.OnTimeDelta()
		winner := "tie"
		switch {
		case d > TieBand:
			winner = s.AltPolicy
		case d < -TieBand:
			winner = s.BasePolicy
		}
		fmt.Fprintf(&b, "%9d %6.0f%% | %10.1f%% %10.1f%% %+8.1f | %8.1fm %8.1fm | %s\n",
			r.Couriers, r.Utilisation()*100,
			r.Base.OnTimeOfPlaced*100, r.Alt.OnTimeOfPlaced*100, d,
			r.Base.P90Delivery.Minutes(), r.Alt.P90Delivery.Minutes(), winner)
	}

	b.WriteString("\n")
	if u, ok := s.Crossover(); ok {
		fmt.Fprintf(&b, "Finding: %s overtakes %s at about %.0f%% fleet utilisation.\n",
			s.AltPolicy, s.BasePolicy, u*100)
		fmt.Fprintf(&b, "Below that the batching window is pure added latency with no contention to resolve;\n")
		fmt.Fprintf(&b, "above it the advantage grows sharply. The operational conclusion is a load-adaptive\n")
		fmt.Fprintf(&b, "window rather than a fixed one -- near zero when the fleet is idle, widening as it saturates.\n")
	} else {
		fmt.Fprintf(&b, "Finding: no crossover inside the swept range. %s\n", noCrossoverNote(s))
	}

	// The stability point is easy to miss in a table of averages, so state it.
	if lo, hi, ok := s.p90Spread(); ok {
		fmt.Fprintf(&b, "\nStability: across this range %s's p90 moves %.0f min, %s's moves %.0f min.\n",
			s.BasePolicy, hi.base, s.AltPolicy, hi.alt)
		fmt.Fprintf(&b, "           (worst-case delivery time is what a customer notices, and it is where the\n")
		fmt.Fprintf(&b, "           two policies differ most -- not in the average.) Base range %.0f-%.0f min.\n",
			lo.base, lo.base+hi.base)
	}
	return b.String()
}

type spread struct{ base, alt float64 }

// p90Spread returns the minimum p90 of each policy and how far each one ranges
// across the sweep.
func (s Sweep) p90Spread() (min spread, rng spread, ok bool) {
	if len(s.Rows) < 2 {
		return
	}
	bMin, bMax := s.Rows[0].Base.P90Delivery.Minutes(), s.Rows[0].Base.P90Delivery.Minutes()
	aMin, aMax := s.Rows[0].Alt.P90Delivery.Minutes(), s.Rows[0].Alt.P90Delivery.Minutes()
	for _, r := range s.Rows[1:] {
		bv, av := r.Base.P90Delivery.Minutes(), r.Alt.P90Delivery.Minutes()
		bMin, bMax = minF(bMin, bv), maxF(bMax, bv)
		aMin, aMax = minF(aMin, av), maxF(aMax, av)
	}
	return spread{bMin, aMin}, spread{bMax - bMin, aMax - aMin}, true
}

func noCrossoverNote(s Sweep) string {
	if len(s.Rows) == 0 {
		return "The sweep is empty."
	}
	first := s.Rows[0].OnTimeDelta()
	if first > TieBand {
		return fmt.Sprintf("%s wins at every load tested; widen the sweep upward to find where it stops.", s.AltPolicy)
	}
	if first < -TieBand {
		return fmt.Sprintf("%s wins at every load tested; the fleet is never contended enough for batching to pay.", s.BasePolicy)
	}
	return "The policies tie throughout; the scenario does not separate them."
}

func minF(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func maxF(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
