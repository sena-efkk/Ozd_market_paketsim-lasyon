// Package branchops models in-store fulfilment: how long picking a basket takes
// and how long it queues behind other baskets.
//
// This is the term most naive dispatchers ignore, and it is usually the largest
// one. A 35-unit grocery basket takes 10-20 minutes to pick; an intra-Bursa ride
// takes 8-15. Ignoring picking -- or ignoring that pickers are a finite resource
// -- makes the dispatcher systematically choose the nearest congested branch over
// a slightly farther idle one.
package branchops

import (
	"time"

	"marketpaket/internal/domain"
)

// PickingModel converts basket shape into picking effort.
//
// Cost is split per-line and per-unit because grabbing three of the same SKU is
// one shelf visit, not three: the walk-and-locate cost is per line, and only the
// marginal handling is per extra unit.
//
// The fixed intake/cart/bagging/handover overhead is NOT here: it varies by
// branch (layout, staffing, format), so it is carried on domain.Branch.BasePrepTime
// and passed into Duration by the caller instead of living as one global constant.
type PickingModel struct {
	PerLineSec float64 // walk to shelf + locate + scan
	PerUnitSec float64 // each additional unit of an already-visited line
	ChilledSec float64 // dairy run, picked late
	FrozenSec  float64 // insulated packing, picked last to limit exposure
}

// DefaultPickingModel holds hand-tuned estimates for a hypermarket floor.
// These are assumptions, not time-and-motion measurements; calibrating them
// against real picking logs is the first thing to do with real data.
func DefaultPickingModel() PickingModel {
	return PickingModel{
		PerLineSec: 22,
		PerUnitSec: 4,
		ChilledSec: 30,
		FrozenSec:  75,
	}
}

// Duration is the hands-on picking time for a basket of the given shape at a
// branch whose fixed overhead is basePrep.
func (m PickingModel) Duration(basePrep time.Duration, lines, units int, tier domain.ColdTier) time.Duration {
	if lines < 0 {
		lines = 0
	}
	// Units beyond the first of each line only cost the marginal handling.
	extra := units - lines
	if extra < 0 {
		extra = 0
	}
	secs := basePrep.Seconds() + float64(lines)*m.PerLineSec + float64(extra)*m.PerUnitSec
	switch tier {
	case domain.ColdFrozen:
		secs += m.FrozenSec
	case domain.ColdChilled:
		secs += m.ChilledSec
	}
	return time.Duration(secs * float64(time.Second))
}
