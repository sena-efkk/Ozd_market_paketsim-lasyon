// Package optimizer scores (branch, courier) candidates for an order and picks
// an assignment. It is deliberately free of any dependency on the simulator:
// everything it needs arrives as arguments, which keeps it unit-testable and
// lets the same engine serve a live deployment.
package optimizer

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
