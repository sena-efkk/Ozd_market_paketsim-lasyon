package optimizer

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"marketpaket/internal/domain"
)

// explainCommitted describes one order's place on a committed tour.
//
// A bundled order needs an explanation a single-order one does not: being third
// of three stops is why it is late, and a summary that only reported its ETA
// would hide the single most important fact about the decision.
func (b *Bundled) explainCommitted(o domain.Order, cd bundle, plan TourPlan,
	c *domain.Courier, stop int, now time.Time) domain.Decision {

	chosen := plan.Cost
	// The tour's breakdown is shared by every stop, but ETA and slack are
	// per-order. Overwriting them here keeps each order's audit record about
	// that order rather than about the tour's last drop.
	chosen.ETA = plan.ETAs[stop]
	chosen.PromiseSlack = o.PromiseBy.Sub(plan.ETAs[stop])

	d := domain.Decision{
		OrderID:   o.ID,
		Policy:    b.Name(),
		DecidedAt: now,
		Evaluated: plan.Permutations,
		Chosen:    &chosen,
	}

	var sb strings.Builder
	timing := fmt.Sprintf("%s to spare", mins(chosen.PromiseSlack))
	if chosen.PromiseSlack < 0 {
		timing = fmt.Sprintf("%s LATE", mins(-chosen.PromiseSlack))
	}

	if plan.Len() == 1 {
		fmt.Fprintf(&sb, "Chose %s via %s alone: ETA %s (%s). Score %.0f = %s.",
			c.ID, cd.branch.Branch.Name, chosen.ETA.Format("15:04"), timing,
			plan.Cost.Total, topTerms(plan.Cost, 3))
		d.Summary = sb.String()
		return d
	}

	fmt.Fprintf(&sb, "Bundled as stop %d of %d on tour with %s via %s: ETA %s (%s). ",
		stop+1, plan.Len(), c.ID, cd.branch.Branch.Name, chosen.ETA.Format("15:04"), timing)
	fmt.Fprintf(&sb, "Tour delivers %s in that order, %.1f km total. ",
		strings.Join(plan.Sequence, " -> "), plan.DistanceM/1000)
	fmt.Fprintf(&sb, "Sequence is the cheapest of %d orderings evaluated. ", plan.Permutations)

	// The sentence only a bundling policy can produce, and the one that answers
	// "why is my order third": what carrying it together actually bought, stated
	// as the trade it is rather than as a saving. This customer is worse off than
	// a solo delivery would have left them; the tour exists because the round did
	// not have a courier each.
	fmt.Fprintf(&sb, "Carrying %d baskets together costs %.1f km and %.0f points per order. "+
		"This stop waits longer than a solo run would have -- the trade bought the round a courier it did not have.",
		plan.Len(), plan.DistanceM/1000/float64(plan.Len()), plan.CostPerOrder())

	d.Summary = sb.String()
	return d
}

// recordDeferred logs a tour the matrix chose but that no longer fits once
// earlier commits in the same round landed.
func (b *Bundled) recordDeferred(d Dispatcher, cd bundle, fresh TourPlan, now time.Time) {
	rule := "unknown"
	if len(fresh.Cost.Violations) > 0 {
		rule = fresh.Cost.Violations[0].Rule
	}
	for _, o := range cd.orders {
		dec := domain.Decision{
			OrderID:    o.ID,
			Policy:     b.Name(),
			DecidedAt:  now,
			Evaluated:  fresh.Permutations,
			Infeasible: 1,
			Summary: fmt.Sprintf(
				"Deferred: the round's own earlier tours made this %d-stop bundle infeasible (%s). Retried next window.",
				len(cd.orders), rule),
		}
		d.RecordDecision(dec)
	}
}

// explainUnplaced says why an order left a round with nothing.
//
// It distinguishes the two cases that matter and that a bare "no courier" would
// conflate: the order had no feasible tour at all (a data or constraint
// problem), or it had one and the round's global solution spent that courier
// somewhere it saved more (the cost of batching, and the thing greedy can never
// report).
func (b *Bundled) explainUnplaced(o domain.Order, cands []bundle, plans [][]TourPlan,
	couriers []*domain.Courier, now time.Time) domain.Decision {

	d := domain.Decision{
		OrderID:   o.ID,
		Policy:    b.Name(),
		DecidedAt: now,
	}

	// Best feasible plan that contained this order, across every bundle it
	// appeared in.
	bestCost := 0.0
	bestCourier := ""
	bestBranch := ""
	bestStops := 0
	found := false
	histogram := map[string]int{}

	for i, cd := range cands {
		if !bundleContains(cd, o.ID) {
			continue
		}
		for j := range plans[i] {
			d.Evaluated++
			p := plans[i][j]
			if !p.Feasible() {
				d.Infeasible++
				if len(p.Cost.Violations) > 0 {
					histogram[p.Cost.Violations[0].Rule]++
				}
				continue
			}
			if !found || p.CostPerOrder() < bestCost {
				bestCost = p.CostPerOrder()
				bestCourier = couriers[j].ID
				bestBranch = cd.branch.Branch.Name
				bestStops = p.Len()
				found = true
			}
		}
	}

	if !found {
		d.Summary = fmt.Sprintf("No feasible tour for %s: all %d candidates eliminated (%s).",
			o.ID, d.Evaluated, ruleHistogram(histogram))
		return d
	}

	plural := ""
	if bestStops > 1 {
		plural = fmt.Sprintf(" as one of %d stops", bestStops)
	}
	d.Summary = fmt.Sprintf(
		"Held: %s via %s was feasible%s at %.0f per order, but the round assigned that courier where it saved more. Retried next window.",
		bestCourier, bestBranch, plural, bestCost)
	return d
}

func bundleContains(b bundle, orderID string) bool {
	for _, o := range b.orders {
		if o.ID == orderID {
			return true
		}
	}
	return false
}

// ruleHistogram renders violation counts, most common first, stable across runs.
func ruleHistogram(counts map[string]int) string {
	if len(counts) == 0 {
		return "none"
	}
	rules := make([]string, 0, len(counts))
	for r := range counts {
		rules = append(rules, r)
	}
	sort.SliceStable(rules, func(i, j int) bool {
		if counts[rules[i]] != counts[rules[j]] {
			return counts[rules[i]] > counts[rules[j]]
		}
		return rules[i] < rules[j]
	})
	parts := make([]string, 0, len(rules))
	for _, r := range rules {
		parts = append(parts, fmt.Sprintf("%d %s", counts[r], r))
	}
	return strings.Join(parts, ", ")
}
