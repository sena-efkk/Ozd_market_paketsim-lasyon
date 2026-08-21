package domain

import (
	"fmt"
	"time"
)

// CostTerm is one named, additive component of a candidate's score.
//
// The optimizer never returns a bare number: it returns the terms that produced
// it. That makes "why this courier and not that one" answerable by construction
// rather than by after-the-fact reconstruction.
type CostTerm struct {
	Name         string  `json:"name"`         // e.g. "picking_wait"
	Raw          float64 `json:"raw"`          // measured value, in Unit
	Unit         string  `json:"unit"`         // "s", "m", ...
	Weight       float64 `json:"weight"`       // penalty weight
	Contribution float64 `json:"contribution"` // Raw * Weight, in score points
	Note         string  `json:"note"`         // human-readable reason
}

// Violation is a breached hard constraint. Any violation eliminates the
// candidate; the reason is kept so the elimination can be explained.
type Violation struct {
	Rule   string `json:"rule"`
	Detail string `json:"detail"`
}

// CostBreakdown is the full evaluation of one (branch, courier) candidate for
// one order.
type CostBreakdown struct {
	BranchID   string `json:"branchId"`
	BranchName string `json:"branchName"`
	CourierID  string `json:"courierId"`

	Terms      []CostTerm  `json:"terms"`
	Violations []Violation `json:"violations,omitempty"`
	Total      float64     `json:"total"`

	// ETA is the projected delivery time, and the intermediate durations that
	// produced it. Exposed separately because the UI shows them directly.
	ETA          time.Time     `json:"eta"`
	Picking      time.Duration `json:"picking"`
	ToBranch     time.Duration `json:"toBranch"`
	ToCustomer   time.Duration `json:"toCustomer"`
	PromiseSlack time.Duration `json:"promiseSlack"` // negative means late
}

// Add records a soft cost term and folds it into the total.
func (c *CostBreakdown) Add(name, unit string, raw, weight float64, note string) {
	c.Terms = append(c.Terms, CostTerm{
		Name:         name,
		Raw:          raw,
		Unit:         unit,
		Weight:       weight,
		Contribution: raw * weight,
		Note:         note,
	})
	c.Total += raw * weight
}

// Reject records a hard-constraint violation, eliminating this candidate.
func (c *CostBreakdown) Reject(rule, detail string) {
	c.Violations = append(c.Violations, Violation{Rule: rule, Detail: detail})
}

// Feasible reports whether the candidate breached no hard constraint.
func (c CostBreakdown) Feasible() bool { return len(c.Violations) == 0 }

// Dominant returns the term contributing most to the total, which is the one
// worth showing first when explaining a choice.
func (c CostBreakdown) Dominant() (CostTerm, bool) {
	if len(c.Terms) == 0 {
		return CostTerm{}, false
	}
	best := c.Terms[0]
	for _, t := range c.Terms[1:] {
		if t.Contribution > best.Contribution {
			best = t
		}
	}
	return best, true
}

// Term looks up a term by name.
func (c CostBreakdown) Term(name string) (CostTerm, bool) {
	for _, t := range c.Terms {
		if t.Name == name {
			return t, true
		}
	}
	return CostTerm{}, false
}

func (c CostBreakdown) String() string {
	if !c.Feasible() {
		return fmt.Sprintf("%s/%s ELIMINATED: %s (%s)",
			c.BranchName, c.CourierID, c.Violations[0].Rule, c.Violations[0].Detail)
	}
	return fmt.Sprintf("%s/%s score=%.0f eta=%s slack=%s",
		c.BranchName, c.CourierID, c.Total,
		c.ETA.Format("15:04:05"), c.PromiseSlack.Round(time.Second))
}

// Decision is the immutable audit record of one assignment choice. It is kept
// even when no assignment was possible, so unserved orders are explainable too.
type Decision struct {
	OrderID   string    `json:"orderId"`
	Policy    string    `json:"policy"`
	DecidedAt time.Time `json:"decidedAt"`

	Chosen   *CostBreakdown  `json:"chosen"` // nil when nothing was feasible
	Rejected []CostBreakdown `json:"rejected"`

	Evaluated  int    `json:"evaluated"`  // candidates scored
	Infeasible int    `json:"infeasible"` // of those, eliminated by hard rules
	Summary    string `json:"summary"`    // generated human-readable verdict
}
