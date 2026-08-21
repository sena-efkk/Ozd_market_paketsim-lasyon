package optimizer

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"marketpaket/internal/domain"
)

// Explain builds the audit record for one order's dispatch choice, including a
// sentence an operations manager can read without knowing the cost function.
//
// cands must already be sorted by Candidates. keepRejected caps how many losing
// candidates are retained; the counts stay exact regardless.
func Explain(o domain.Order, cands []domain.CostBreakdown, policy string, now time.Time, keepRejected int) domain.Decision {
	d := domain.Decision{
		OrderID:   o.ID,
		Policy:    policy,
		DecidedAt: now,
		Evaluated: len(cands),
	}

	var feasible []domain.CostBreakdown
	for _, c := range cands {
		if c.Feasible() {
			feasible = append(feasible, c)
		} else {
			d.Infeasible++
		}
	}

	if len(feasible) == 0 {
		d.Summary = fmt.Sprintf("No feasible option for %s: all %d candidates eliminated (%s).",
			o.ID, len(cands), reasonHistogram(cands))
		d.Rejected = trim(cands, keepRejected)
		return d
	}

	best := feasible[0]
	d.Chosen = &best
	d.Rejected = trim(cands[1:], keepRejected)
	d.Summary = summarise(o, best, feasible, cands)
	return d
}

func summarise(o domain.Order, best domain.CostBreakdown, feasible, all []domain.CostBreakdown) string {
	var b strings.Builder

	timing := fmt.Sprintf("%s to spare", mins(best.PromiseSlack))
	if best.PromiseSlack < 0 {
		timing = fmt.Sprintf("%s LATE", mins(-best.PromiseSlack))
	}
	fmt.Fprintf(&b, "Chose %s via %s: ETA %s (%s). ",
		best.CourierID, best.BranchName, best.ETA.Format("15:04"), timing)

	fmt.Fprintf(&b, "Score %.0f = ", best.Total)
	fmt.Fprint(&b, topTerms(best, 3))

	// The comparison that actually answers "why not the other one": the best
	// candidate that differs in branch, since branch choice is the decision an
	// operator will question.
	if alt, ok := bestOtherBranch(feasible, best.BranchID); ok {
		gap := alt.Total - best.Total
		reason := "overall cost"
		if t, ok := biggestDifference(best, alt); ok {
			reason = t
		}
		fmt.Fprintf(&b, ". Runner-up %s via %s costs %.0f more, driven by %s",
			alt.CourierID, alt.BranchName, gap, reason)
		if alt.PromiseSlack < 0 {
			fmt.Fprintf(&b, " (and would miss the promise by %s)", mins(-alt.PromiseSlack))
		}
	}

	if inf := len(all) - len(feasible); inf > 0 {
		fmt.Fprintf(&b, ". %d of %d candidates were eliminated (%s)", inf, len(all), reasonHistogram(all))
	}
	b.WriteString(".")
	return b.String()
}

// mins renders a duration the way an operator reads it, not the way Go prints it.
func mins(d time.Duration) string {
	m := int(d.Round(time.Minute).Minutes())
	switch {
	case m == 0:
		return "under a minute"
	case m == 1:
		return "1 min"
	case m < 60:
		return fmt.Sprintf("%d min", m)
	default:
		return fmt.Sprintf("%dh%02dm", m/60, m%60)
	}
}

// topTerms renders the n largest contributions, which is what makes a score
// legible: "mostly customer_wait, then branch_load".
func topTerms(c domain.CostBreakdown, n int) string {
	terms := make([]domain.CostTerm, 0, len(c.Terms))
	for _, t := range c.Terms {
		if t.Contribution != 0 {
			terms = append(terms, t)
		}
	}
	sort.SliceStable(terms, func(i, j int) bool { return terms[i].Contribution > terms[j].Contribution })
	if len(terms) > n {
		terms = terms[:n]
	}
	parts := make([]string, 0, len(terms))
	for _, t := range terms {
		parts = append(parts, fmt.Sprintf("%s %.0f", t.Name, t.Contribution))
	}
	return strings.Join(parts, " + ")
}

// bestOtherBranch finds the cheapest feasible candidate at a different branch.
func bestOtherBranch(feasible []domain.CostBreakdown, branchID string) (domain.CostBreakdown, bool) {
	for _, c := range feasible {
		if c.BranchID != branchID {
			return c, true
		}
	}
	return domain.CostBreakdown{}, false
}

// biggestDifference names the term where two candidates diverge most, which is
// the honest answer to "what tipped it".
func biggestDifference(a, b domain.CostBreakdown) (string, bool) {
	var name string
	var biggest float64
	for _, tb := range b.Terms {
		var av float64
		if ta, ok := a.Term(tb.Name); ok {
			av = ta.Contribution
		}
		if diff := tb.Contribution - av; diff > biggest {
			biggest, name = diff, tb.Name
		}
	}
	if name == "" {
		return "", false
	}
	return name, true
}

// reasonHistogram counts elimination rules, most common first.
func reasonHistogram(cands []domain.CostBreakdown) string {
	counts := map[string]int{}
	for _, c := range cands {
		for _, v := range c.Violations {
			counts[v.Rule]++
		}
	}
	if len(counts) == 0 {
		return "none"
	}
	rules := make([]string, 0, len(counts))
	for r := range counts {
		rules = append(rules, r)
	}
	// Sort by count then name so the string is stable across runs.
	sort.Slice(rules, func(i, j int) bool {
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

func trim(cs []domain.CostBreakdown, n int) []domain.CostBreakdown {
	if n <= 0 || len(cs) == 0 {
		return nil
	}
	if len(cs) > n {
		cs = cs[:n]
	}
	out := make([]domain.CostBreakdown, len(cs))
	copy(out, cs)
	return out
}
