package domain

import "time"

// Branch is a physical Özdilek store that can fulfil orders.
type Branch struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Loc  Point  `json:"loc"`

	// ServiceRadiusM bounds the delivery area. Orders outside it are a hard
	// constraint violation, which cheaply prunes most of the candidate space.
	ServiceRadiusM float64 `json:"serviceRadiusM"`

	// Pickers is how many orders this branch can pick concurrently. This is
	// the capacity that makes "nearest branch" the wrong answer under load.
	Pickers int `json:"pickers"`

	// BasePrepTime is this branch's fixed intake/cart/bagging/handover overhead,
	// before any per-line or per-unit picking effort. It varies by branch --
	// layout, staffing, and format (hypermarket vs. a small-format market) all
	// change it -- so it lives on the branch rather than as one global constant.
	BasePrepTime time.Duration `json:"basePrepTime"`

	// ColdCapability is the strictest temperature class this branch can handle:
	// ColdNone for ambient only, ColdChilled with refrigeration, ColdFrozen with
	// freezers. A basket may not be sent to a branch that cannot hold it.
	ColdCapability ColdTier `json:"coldCapability"`

	OpenFrom time.Duration `json:"openFrom"` // since local midnight
	OpenTo   time.Duration `json:"openTo"`
}

// Serves reports whether dst falls inside the branch's delivery area.
func (b Branch) Serves(dst Point) bool {
	return HaversineM(b.Loc, dst) <= b.ServiceRadiusM
}

// OpenAt reports whether the branch is open at wall-clock time t.
func (b Branch) OpenAt(t time.Time) bool {
	since := time.Duration(t.Hour())*time.Hour +
		time.Duration(t.Minute())*time.Minute +
		time.Duration(t.Second())*time.Second
	return since >= b.OpenFrom && since < b.OpenTo
}
