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
	CourierReturning                      // heading back to a base
	CourierOffShift
)

var courierStateNames = map[CourierState]string{
	CourierIdle:       "idle",
	CourierToBranch:   "to_branch",
	CourierAtBranch:   "at_branch",
	CourierToCustomer: "to_customer",
	CourierReturning:  "returning",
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
func (s CourierState) Available() bool { return s == CourierIdle || s == CourierReturning }

// Courier is a delivery rider.
type Courier struct {
	ID       string       `json:"id"`
	Loc      Point        `json:"loc"`
	State    CourierState `json:"state"`
	ShiftEnd time.Time    `json:"shiftEnd"`

	// HomeBranchID is where the courier returns when idle. Couriers are not
	// locked to it — any branch may dispatch any courier.
	HomeBranchID string `json:"homeBranchId"`

	// AssignmentID is the order currently held, empty when free.
	AssignmentID string `json:"assignmentId,omitempty"`

	// SpeedKmh is the free-flow riding speed before traffic multipliers.
	SpeedKmh float64 `json:"speedKmh"`

	// DistanceM accumulates lifetime ridden distance, for the km/order metric.
	DistanceM float64 `json:"distanceM"`

	// BusySince/BusyTotal track utilisation.
	BusyTotal time.Duration `json:"busyTotal"`
}
