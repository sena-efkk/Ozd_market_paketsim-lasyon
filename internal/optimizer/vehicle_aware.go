package optimizer

import (
	"fmt"
	"time"

	"marketpaket/internal/domain"
)

// DefaultVehicleAwareSplitUnits is the starting calibration for "small enough
// to dispatch immediately": sampleBasket's median basket is near 11 units
// (see tour.go's DefaultTourLimits), so 15 sits just above a single typical
// basket -- big enough that most single-basket orders qualify, small enough
// that a genuinely bulky order still waits for the windowed/tour pipeline.
// NewScenario overrides this with the actual configured moto capacity when
// FleetMix names one (see scenario.go), which is the more principled number
// whenever it is available.
const DefaultVehicleAwareSplitUnits = 15

// VehicleAware is a fourth dispatch policy: small baskets are dispatched the
// instant a courier is free (an embedded Greedy, no window), while baskets
// too big for that go through an embedded Batched, which waits for its
// window and solves the round as one global assignment.
//
// This is not a new dispatch algorithm. Greedy already dispatches with zero
// window, and Batched already waits and solves globally -- "moto = always
// immediate" is just "route moto-sized orders through the policy that is
// already immediate". The two are combined rather than picked once per
// scenario because a real mixed fleet needs BOTH behaviours running at the
// same time: a large order should still get the batching/bundling benefit
// even while small orders are being dispatched around it without waiting.
//
// It does not duplicate the vehicle_capacity hard constraint (see
// engine.go/tour.go): that already stops an oversized basket from being
// assigned to an under-capacity courier no matter which half handles it.
// SplitUnits only controls DISPATCH TIMING -- which pipeline an order tries
// first -- not eligibility.
type VehicleAware struct {
	Immediate *Greedy
	Windowed  *Batched

	// SplitUnits is the basket-size cutoff: orders at or under it go through
	// Immediate first, orders above it go straight to Windowed. See
	// DefaultVehicleAwareSplitUnits.
	SplitUnits int
}

func NewVehicleAware() *VehicleAware {
	return &VehicleAware{
		Immediate:  NewGreedy(),
		Windowed:   NewBatched(),
		SplitUnits: DefaultVehicleAwareSplitUnits,
	}
}

func (v *VehicleAware) Name() string {
	return fmt.Sprintf("vehicle_aware(split=%d,%s)", v.SplitUnits, v.Windowed.Name())
}

func (v *VehicleAware) Tick(eng *Engine, d Dispatcher, pending []*domain.Order, now time.Time) int {
	var small, large []*domain.Order
	for _, o := range pending {
		if o.ItemCount() <= v.SplitUnits {
			small = append(small, o)
		} else {
			large = append(large, o)
		}
	}

	assigned := v.Immediate.Tick(eng, d, small, now)

	// Anything small that Immediate could not place right now (no eligible
	// courier free at this instant, or every candidate infeasible) still
	// needs a path forward -- falling into the windowed pipeline alongside
	// the large orders is exactly what plain Batched would have done with
	// it, so nothing is stranded waiting on a pipeline that will never
	// revisit it. World.Commit mutates the order in place on success (see
	// Runner/World), so checking Status here reflects what Immediate just
	// did without any extra bookkeeping.
	for _, o := range small {
		if o.Status == domain.OrderPending {
			large = append(large, o)
		}
	}

	assigned += v.Windowed.Tick(eng, d, large, now)
	return assigned
}
