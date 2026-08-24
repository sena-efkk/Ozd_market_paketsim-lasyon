package domain

import "time"

// Tour is one multi-drop trip: a courier picks up several baskets at a single
// branch, then delivers them in a fixed sequence.
//
// SEALED BY CONSTRUCTION. Once NewTour returns, the stop list never changes --
// no order is inserted into a tour already under way. That is a deliberate
// scope decision, not an oversight: dynamic insertion means re-planning a
// route mid-flight, which invalidates every ETA the cost model already
// committed to and turns the courier state machine into a re-entrant mess. A
// courier takes what the batching window gave it, runs the tour, and only then
// becomes available again. Because of that, the whole feature rests on
// CourierState.Available() being false for the entire tour, which it is:
// available means idle-or-returning, and both only happen once Done() is true.
//
// Single-branch by design too. Every order in a tour is picked at BranchID, so
// there is exactly one pickup and then a pure delivery sequence. Collecting
// from several branches would be a pickup-and-delivery problem with precedence
// constraints -- far harder, and wrong for grocery, where a courier shuttling
// between stores is not something an operation would ever dispatch.
type Tour struct {
	ID        string `json:"id"`
	CourierID string `json:"courierId"`
	BranchID  string `json:"branchId"`

	// OrderIDs is the delivery sequence, already optimised. Deliberately ids
	// and not *Order: the World owns every order behind a mutex, and holding
	// pointers here would both duplicate orders in the dashboard payload and
	// let the ticking goroutine mutate a basket the HTTP handler is
	// serialising. Resolve through World.Order, the same way Assignment
	// already does.
	OrderIDs []string `json:"orderIds"`

	// Stop is the index in OrderIDs the courier is currently delivering to.
	//
	// It says nothing about whether the courier has reached the branch yet:
	// Stop is 0 both while riding to pick up and while riding to the first
	// doorstep. CourierState carries that distinction (CourierToBranch vs
	// CourierToCustomer) and is the only thing that should be read for it.
	Stop int `json:"stop"`

	CreatedAt time.Time `json:"createdAt"`
}

// NewTour seals a tour around a delivery sequence.
//
// The id is supplied by the caller rather than generated here. Generating one
// would mean a counter or a random source inside domain, and a run must be
// reproducible from its seed alone -- an id that varies between two runs of the
// same scenario would make the A/B comparison non-deterministic in a way
// nothing would catch.
//
// It panics on an empty sequence, matching World's treatment of duplicate ids:
// a tour with no stops can only come from broken candidate generation, and the
// alternative is a courier that silently rides to a branch, picks up nothing,
// and returns -- a run that completes and reports wrong numbers. Loud beats
// wrong here.
func NewTour(id, courierID, branchID string, orderIDs []string, now time.Time) *Tour {
	if len(orderIDs) == 0 {
		panic("domain: NewTour with no orders")
	}
	seq := make([]string, len(orderIDs)) // copied so the caller cannot mutate a sealed tour
	copy(seq, orderIDs)
	return &Tour{
		ID:        id,
		CourierID: courierID,
		BranchID:  branchID,
		OrderIDs:  seq,
		CreatedAt: now,
	}
}

// Len is the number of stops.
func (t *Tour) Len() int { return len(t.OrderIDs) }

// Done reports whether every stop has been delivered.
func (t *Tour) Done() bool { return t.Stop >= len(t.OrderIDs) }

// CurrentOrderID is the order the courier is heading to, false once done.
func (t *Tour) CurrentOrderID() (string, bool) {
	if t.Done() {
		return "", false
	}
	return t.OrderIDs[t.Stop], true
}

// Advance moves to the next stop. Calling it on a finished tour is a no-op
// rather than an error, so a runner that ticks once more cannot walk Stop past
// the end and turn Done() into a moving target.
func (t *Tour) Advance() {
	if !t.Done() {
		t.Stop++
	}
}

// Remaining is the undelivered stops, in order.
func (t *Tour) Remaining() []string {
	if t.Done() {
		return nil
	}
	return t.OrderIDs[t.Stop:]
}

// StopIndexOf reports where an order sits in the sequence, and false if the
// order is not on this tour.
func (t *Tour) StopIndexOf(orderID string) (int, bool) {
	for i, id := range t.OrderIDs {
		if id == orderID {
			return i, true
		}
	}
	return 0, false
}
