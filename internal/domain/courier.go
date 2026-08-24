package domain

import "time"

// CourierState is the courier lifecycle. Transitions are driven by the
// simulator (or by real courier check-ins in a production deployment).
type CourierState int

const (
	CourierIdle       CourierState = iota // free, awaiting assignment
	CourierToBranch                       // riding to the pickup branch
	CourierAtBranch                       // waiting for picking to finish
	CourierToCustomer                     // carrying the order
	CourierAtCustomer                     // handing the basket over
	CourierReturning                      // heading back to a base
	CourierOnBreak                        // courier-initiated, not dispatchable
	CourierOffShift
)

var courierStateNames = map[CourierState]string{
	CourierIdle:       "idle",
	CourierToBranch:   "to_branch",
	CourierAtBranch:   "at_branch",
	CourierToCustomer: "to_customer",
	CourierAtCustomer: "at_customer",
	CourierReturning:  "returning",
	CourierOnBreak:    "on_break",
	CourierOffShift:   "off_shift",
}

func (s CourierState) String() string {
	if n, ok := courierStateNames[s]; ok {
		return n
	}
	return "unknown"
}

func (s CourierState) MarshalJSON() ([]byte, error) {
	return []byte(`"` + s.String() + `"`), nil
}

// Available reports whether the courier can take a new assignment.
//
// This is also what makes a multi-drop Tour sealed (see domain.Tour): a courier
// part-way through a tour is in CourierToBranch, CourierAtBranch or
// CourierToCustomer, none of which are available, so no policy can hand it
// another order until the whole tour is finished. Widening this set would
// silently re-introduce dynamic insertion.
//
// CourierOnBreak is excluded the same way: a courier who has taken a break
// (see Runner.StartBreak) must not be handed a new order mid-break, exactly
// like a mid-tour courier must not be handed a second one.
func (s CourierState) Available() bool { return s == CourierIdle || s == CourierReturning }

// Courier is a delivery rider.
type Courier struct {
	ID       string       `json:"id"`
	Plate    string       `json:"plate"`
	Loc      Point        `json:"loc"`
	State    CourierState `json:"state"`
	ShiftEnd time.Time    `json:"shiftEnd"`

	// HomeBranchID is where the courier returns when idle. Couriers are not
	// locked to it — any branch may dispatch any courier.
	HomeBranchID string `json:"homeBranchId"`

	// AssignmentID is the order currently held, empty when free.
	//
	// On a multi-drop tour this is the order at the tour's CURRENT stop, updated
	// as the tour advances -- not the whole manifest. Keeping its meaning
	// narrow is what lets the existing single-order machinery (the runner's
	// leg handling, the dashboard's per-courier readout, the assignment lookup
	// in metrics) work unchanged whether a tour has one stop or three.
	AssignmentID string `json:"assignmentId,omitempty"`

	// TourID is the multi-drop trip this courier is running, empty when free or
	// on no tour. The Tour itself lives in the World, addressed by this id, for
	// the same ownership reason Assignment does: one writer, one mutex, and a
	// dashboard payload that carries ids rather than duplicated baskets.
	TourID string `json:"tourId,omitempty"`

	// SpeedKmh is the free-flow riding speed before traffic multipliers.
	SpeedKmh float64 `json:"speedKmh"`

	// DistanceM accumulates lifetime ridden distance, for the km/order metric.
	DistanceM float64 `json:"distanceM"`

	// BusySince/BusyTotal track utilisation.
	BusyTotal time.Duration `json:"busyTotal"`
}
