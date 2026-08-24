package metrics

import (
	"fmt"
	"strings"
	"time"
)

// MultiSweepRow is one fleet size measured under every policy in a MultiSweep.
type MultiSweepRow struct {
	Couriers int      `json:"couriers"`
	Reports  []Report `json:"reports"` // parallel to MultiSweep.Policies
}

// MultiSweep is a load sweep across an arbitrary number of policies, at one
// fixed SLA promise.
//
// This is a SEPARATE type from Sweep, not a generalisation of it. Sweep's
// base/alt shape is the regression anchor quoted throughout this project's
// README (crossover ~67% utilisation, p90 spread 101/18 min over greedy vs
// batched) -- changing its JSON shape or Render output would silently
// invalidate every comparison against a report saved before this type
// existed. MultiSweep is purely additive: it exists for three-or-more-policy
// comparisons (adding "bundled"), and Sweep is untouched.
type MultiSweep struct {
	Policies   []string        `json:"policies"`
	Seed       int64           `json:"seed"`
	Promise    time.Duration   `json:"promise"`
	Orders     int             `json:"orders"`
	Provenance Provenance      `json:"provenance"`
	Rows       []MultiSweepRow `json:"rows"`
}

// Render prints one row per fleet size, one column group per policy:
// on-time-of-placed%, p90 delivery, and km per delivered order. Km/order is
// included even though the two-policy Sweep omits it, because it is the
// metric that shows bundled's actual trade -- less distance, later delivery --
// that on-time% and p90 alone do not make legible side by side.
func (s MultiSweep) Render() string {
	var b strings.Builder

	fmt.Fprintf(&b, "Load sweep: %s, seed %d, promise %s, %d orders\n",
		strings.Join(s.Policies, " vs "), s.Seed, s.Promise, s.Orders)
	fmt.Fprintf(&b, "Routing:    %s\n", s.Provenance.RouteProvider)
	for _, w := range s.Provenance.Warnings() {
		fmt.Fprintf(&b, "  ! %s\n", w)
	}
	b.WriteString("\n")

	fmt.Fprintf(&b, "%9s %6s |", "couriers", "busy")
	for _, p := range s.Policies {
		fmt.Fprintf(&b, "  %-24s|", fmt.Sprintf("%s: ot / p90 / km", p))
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "%s\n", strings.Repeat("-", 18+len(s.Policies)*26))

	for _, r := range s.Rows {
		// The reference fleet-busyness figure. Each policy has its own
		// utilisation -- bundling a fleet moves fewer trips per order, so its
		// own busy% differs from greedy's on the same headcount, and THAT gap
		// is part of the finding, not noise to average away. This column is
		// only the first policy's, as an orientation figure for the row.
		busy := 0.0
		if len(r.Reports) > 0 {
			busy = r.Reports[0].CourierUtilisation
		}
		fmt.Fprintf(&b, "%9d %5.0f%% |", r.Couriers, busy*100)
		for _, rep := range r.Reports {
			fmt.Fprintf(&b, " %5.1f%% %5.0fm %6.2f |",
				rep.OnTimeOfPlaced*100, rep.P90Delivery.Minutes(), rep.KmPerOrder)
		}
		b.WriteString("\n")
	}

	b.WriteString("\nBest on-time/placed per fleet size: ")
	for i, r := range s.Rows {
		if i > 0 {
			b.WriteString(", ")
		}
		best, bestV := "?", -1.0
		for j, rep := range r.Reports {
			if j < len(s.Policies) && rep.OnTimeOfPlaced > bestV {
				best, bestV = s.Policies[j], rep.OnTimeOfPlaced
			}
		}
		fmt.Fprintf(&b, "%d:%s", r.Couriers, best)
	}
	b.WriteString("\n")
	return b.String()
}
