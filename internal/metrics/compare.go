package metrics

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Render prints one report as an aligned block.
func (r Report) Render() string {
	var b strings.Builder
	fmt.Fprintf(&b, "policy            %s\n", r.Policy)
	fmt.Fprintf(&b, "seed              %d\n", r.Seed)
	fmt.Fprintf(&b, "window            %s -> %s (%s)\n",
		r.Start.Format("Mon 15:04"), r.End.Format("15:04"), r.Elapsed)
	fmt.Fprintf(&b, "couriers          %d\n\n", r.Couriers)

	fmt.Fprintf(&b, "orders            %d spawned, %d delivered, %d in flight, %d pending, %d dropped\n",
		r.Spawned, r.Delivered, r.InFlight, r.Pending, r.Dropped)
	// Placed-basis first: it is the number a customer would recognise, and unlike
	// the delivered-basis rate it cannot be flattered by abandoning the orders
	// that were going to be late. Both are shown so the gap between them is
	// visible rather than hidden.
	fmt.Fprintf(&b, "on time / placed  %.1f%% (%d of %d orders placed)\n",
		r.OnTimeOfPlaced*100, r.OnTime, r.Spawned)
	fmt.Fprintf(&b, "on time / delivd  %.1f%% (%d of %d delivered)\n",
		r.OnTimeRate*100, r.OnTime, r.Delivered)
	fmt.Fprintf(&b, "service rate      %.1f%% (ceiling %.1f%%: %d order(s) no branch could fulfil)\n",
		r.ServiceRate*100, r.ServiceCeiling*100, r.DroppedUnservable)
	// Split the drops: only the timeout half is something a policy change can
	// move. Reporting one total invites blaming the dispatcher for a catalogue
	// or coverage gap it cannot influence.
	fmt.Fprintf(&b, "dropped           %d total = %d unservable + %d dispatch timeout\n",
		r.Dropped, r.DroppedUnservable, r.DroppedTimeout)
	fmt.Fprintf(&b, "delivery time     mean %s / p50 %s / p90 %s / max %s\n",
		dur(r.MeanDelivery), dur(r.P50Delivery), dur(r.P90Delivery), dur(r.MaxDelivery))
	if r.Late > 0 {
		fmt.Fprintf(&b, "when late         %d orders, mean overshoot %s\n", r.Late, dur(r.MeanLateness))
	}
	fmt.Fprintf(&b, "distance          %.1f km total, %.2f km per delivered order\n", r.TotalKm, r.KmPerOrder)
	fmt.Fprintf(&b, "courier busy      %.1f%% of fleet-time\n", r.CourierUtilisation*100)
	fmt.Fprintf(&b, "picking queue     mean wait %s\n", dur(r.MeanQueueWait))
	fmt.Fprintf(&b, "courier idle      mean %s waiting at branch\n", dur(r.MeanCourierIdle))

	if len(r.OrdersPerBranch) > 0 {
		ids := make([]string, 0, len(r.OrdersPerBranch))
		for id := range r.OrdersPerBranch {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		parts := make([]string, 0, len(ids))
		for _, id := range ids {
			parts = append(parts, fmt.Sprintf("%s=%d", id, r.OrdersPerBranch[id]))
		}
		fmt.Fprintf(&b, "per branch        %s\n", strings.Join(parts, "  "))
	}
	return b.String()
}

// metric describes one comparable row: how to read it and which direction is an
// improvement.
type metric struct {
	name           string
	value          func(Report) float64
	format         func(float64) string
	higherIsBetter bool
}

var rows = []metric{
	// Placed-basis first: it is the honest headline. The delivered-basis rate sits
	// directly beneath it so the gap between them is visible rather than hidden.
	{"on-time / placed", func(r Report) float64 { return r.OnTimeOfPlaced * 100 }, pctFmt, true},
	{"on-time / delivered", func(r Report) float64 { return r.OnTimeRate * 100 }, pctFmt, true},
	{"service rate", func(r Report) float64 { return r.ServiceRate * 100 }, pctFmt, true},
	{"delivered", func(r Report) float64 { return float64(r.Delivered) }, intFmt, true},
	// Only timeouts are attributable to the policy; unservable orders are shown
	// so the reader can see they are identical between the two runs.
	{"dropped (timeout)", func(r Report) float64 { return float64(r.DroppedTimeout) }, intFmt, false},
	{"dropped (unservable)", func(r Report) float64 { return float64(r.DroppedUnservable) }, intFmt, false},
	{"mean delivery", func(r Report) float64 { return r.MeanDelivery.Minutes() }, minFmt, false},
	{"p90 delivery", func(r Report) float64 { return r.P90Delivery.Minutes() }, minFmt, false},
	{"km per order", func(r Report) float64 { return r.KmPerOrder }, kmFmt, false},
	{"courier busy", func(r Report) float64 { return r.CourierUtilisation * 100 }, pctFmt, true},
	{"picking queue wait", func(r Report) float64 { return r.MeanQueueWait.Minutes() }, minFmt, false},
	{"courier idle at branch", func(r Report) float64 { return r.MeanCourierIdle.Minutes() }, minFmt, false},
}

func pctFmt(v float64) string { return fmt.Sprintf("%.1f%%", v) }
func intFmt(v float64) string { return fmt.Sprintf("%.0f", v) }
func minFmt(v float64) string { return fmt.Sprintf("%.1f min", v) }
func kmFmt(v float64) string  { return fmt.Sprintf("%.2f km", v) }

// Compare renders a side-by-side table of two runs of the same scenario.
//
// It refuses to compare runs on different seeds. Two policies measured on
// different order streams tell you nothing about the policies, and presenting
// such a table would be the single most misleading thing this tool could do.
func Compare(base, alt Report) (string, error) {
	if base.Seed != alt.Seed {
		return "", fmt.Errorf("refusing to compare seed %d against seed %d: "+
			"a policy comparison is only meaningful on an identical order stream",
			base.Seed, alt.Seed)
	}
	if base.Spawned != alt.Spawned {
		return "", fmt.Errorf("refusing to compare %d orders against %d: "+
			"same seed but different demand means the scenarios differ",
			base.Spawned, alt.Spawned)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Scenario: seed %d, %s -> %s, %d couriers, %d orders\n",
		base.Seed, base.Start.Format("Mon 15:04"), base.End.Format("15:04"),
		base.Couriers, base.Spawned)
	fmt.Fprintf(&b, "Routing:  %s\n", base.Provenance.RouteProvider)
	for _, w := range base.Provenance.Warnings() {
		fmt.Fprintf(&b, "  ! %s\n", w)
	}
	b.WriteString("\n")

	fmt.Fprintf(&b, "%-24s %14s %14s %14s\n", "metric", base.Policy, alt.Policy, "change")
	fmt.Fprintf(&b, "%s\n", strings.Repeat("-", 70))
	for _, m := range rows {
		bv, av := m.value(base), m.value(alt)
		fmt.Fprintf(&b, "%-24s %14s %14s %14s\n",
			m.name, m.format(bv), m.format(av), delta(bv, av, m.higherIsBetter))
	}
	b.WriteString("\n" + verdict(base, alt) + "\n")
	return b.String(), nil
}

// delta renders the change with an explicit better/worse marker, so nobody has
// to remember whether a rising number is good.
func delta(base, alt float64, higherIsBetter bool) string {
	d := alt - base
	if d == 0 {
		return "="
	}
	sign := "+"
	if d < 0 {
		sign = ""
	}
	improved := (d > 0) == higherIsBetter
	mark := "worse"
	if improved {
		mark = "better"
	}
	return fmt.Sprintf("%s%.1f %s", sign, d, mark)
}

// verdict states the headline honestly, including the case where the new policy
// is not actually better. A harness that can only report success is not a
// measurement.
func verdict(base, alt Report) string {
	dOnTime := (alt.OnTimeOfPlaced - base.OnTimeOfPlaced) * 100
	dP90 := alt.P90Delivery - base.P90Delivery

	switch {
	case dOnTime > 0.5 && dP90 <= 0:
		return fmt.Sprintf("Verdict: %s beats %s -- on-time up %.1f points and p90 down %s on the same orders.",
			alt.Policy, base.Policy, dOnTime, dur(-dP90))
	case dOnTime > 0.5:
		return fmt.Sprintf("Verdict: %s raises on-time by %.1f points but p90 worsens by %s. A trade, not a win.",
			alt.Policy, dOnTime, dur(dP90))
	case dOnTime < -0.5:
		return fmt.Sprintf("Verdict: %s is WORSE than %s -- on-time down %.1f points. Do not ship it on this evidence.",
			alt.Policy, base.Policy, -dOnTime)
	default:
		return fmt.Sprintf("Verdict: no meaningful difference in on-time rate (%.1f points). "+
			"Either the scenario is not loaded enough to separate the policies, or the change does not matter here.",
			dOnTime)
	}
}

func dur(d time.Duration) string {
	if d == 0 {
		return "0"
	}
	m := d.Minutes()
	if m < 1 {
		return fmt.Sprintf("%.0fs", d.Seconds())
	}
	return fmt.Sprintf("%.1fm", m)
}
