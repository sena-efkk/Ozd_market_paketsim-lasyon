// Package optimizer scores (branch, courier) candidates for an order and picks
// an assignment. It is deliberately free of any dependency on the simulator:
// everything it needs arrives as arguments, which keeps it unit-testable and
// lets the same engine serve a live deployment.
package optimizer

import (
	"fmt"
	"time"

	"marketpaket/internal/domain"
)

// ColdChainLimits caps how long a basket may spend in transit, by temperature
// class, measured FROM PICKUP rather than from when the order was placed. Ice
// cream starts melting when it leaves the freezer, not when the customer taps
// "order" -- charging the limit from placement would penalise a long picking
// queue for a risk it does not create.
//
// A zero limit means unconstrained. Both default to zero so the constraint is
// opt-in: turning it on changes which candidates are feasible and therefore every
// measured result, so it has to be an explicit choice that gets re-measured
// rather than a silent default.
type ColdChainLimits struct {
	Chilled time.Duration
	Frozen  time.Duration
}

// For returns the limit applying to a basket of tier t, or 0 for no limit.
func (c ColdChainLimits) For(t domain.ColdTier) time.Duration {
	switch t {
	case domain.ColdFrozen:
		return c.Frozen
	case domain.ColdChilled:
		return c.Chilled
	}
	return 0
}

// Enabled reports whether any limit is set.
func (c ColdChainLimits) Enabled() bool { return c.Chilled > 0 || c.Frozen > 0 }

func (c ColdChainLimits) String() string {
	if !c.Enabled() {
		return "off"
	}
	return fmt.Sprintf("chilled=%s frozen=%s", orNone(c.Chilled), orNone(c.Frozen))
}

func orNone(d time.Duration) string {
	if d <= 0 {
		return "none"
	}
	return d.String()
}

// Weights converts operational costs into comparable penalty points.
//
// The unit is "one second of customer waiting". Every other term is expressed
// as how many seconds of customer wait it is worth trading away, which keeps
// the numbers arguable in an operations review instead of arbitrary.
type Weights struct {
	// ETASec prices total customer wait: placement to delivery.
	ETASec float64

	// LatenessSec prices each second past the promised time, on top of ETASec.
	// Breaching an SLA is worse than being uniformly slow, so this is the
	// dominant term once a candidate goes late.
	LatenessSec float64

	// CourierDistM prices distance ridden. A proxy for fuel, wear, and the
	// opportunity cost of tying up a courier.
	CourierDistM float64

	// CourierIdleSec prices a courier standing at the branch waiting for
	// picking to finish.
	//
	// This overlaps with ETASec, since idle time is inside the ETA. That is
	// intentional, not an oversight: the two measure different things -- one is
	// the customer's wait, the other is waste of the scarcest resource in the
	// system. A candidate that keeps a courier parked for eight minutes is worse
	// than its ETA alone suggests.
	CourierIdleSec float64

	// BranchLoad prices sending work to an already-saturated branch, scaled by
	// picker utilisation in [0,1]. Forward-looking: the queue wait this order
	// suffers is already in its ETA, but the congestion it *adds* is paid by
	// orders that have not arrived yet, and nothing else in the score sees them.
	BranchLoad float64

	// MotoDistanceMultiplier scales CourierDistM for VehicleMoto candidates
	// only (van and unspecified are unaffected). Zero (the default) is off --
	// distance is priced identically for every vehicle type, today's
	// behaviour. This exists because the plain distance term alone does NOT
	// naturally route motos to nearby orders: the assignment problem
	// minimises TOTAL fleet cost, and basket size (which vehicle_capacity
	// gates on) is independent of delivery distance in this demand model, so
	// a moto can end up on a far order purely because it was the cheaper
	// trade for the round as a whole. Measured on a 4-van/8-moto fleet: with
	// this at 0, motos rode 30% FARTHER than vans on average (2777m vs
	// 2134m) -- the opposite of the intended "moto stays local" operating
	// model.
	MotoDistanceMultiplier float64
}

// motoAwareDistWeight returns CourierDistM, scaled by MotoDistanceMultiplier
// for a moto candidate. Shared by Score and ScoreTour so the two price
// distance identically, the same way both already share every other weight.
func (w Weights) motoAwareDistWeight(vt domain.VehicleType) float64 {
	if vt == domain.VehicleMoto && w.MotoDistanceMultiplier > 0 {
		return w.CourierDistM * w.MotoDistanceMultiplier
	}
	return w.CourierDistM
}

// DefaultWeights is the starting calibration. These are policy choices, not
// measurements; the comparison harness exists so changing them can be justified
// with numbers.
func DefaultWeights() Weights {
	return Weights{
		ETASec:         1.0,
		LatenessSec:    4.0,  // a late delivery costs 5x its seconds in total
		CourierDistM:   0.02, // 1 km ~ 20 points ~ 20s of customer wait
		CourierIdleSec: 1.5,
		BranchLoad:     300, // a fully saturated branch ~ 5 minutes of penalty
	}
}
