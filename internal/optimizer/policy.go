package optimizer

import (
	"time"

	"marketpaket/internal/domain"
)

// Dispatcher is the write surface a policy needs. Defining it here rather than
// taking the simulator's world type keeps the optimizer free of any dependency
// on the simulator, and lets a live deployment supply its own implementation.
type Dispatcher interface {
	Branches() []BranchState
	AvailableCouriers(now time.Time) []*domain.Courier
	Commit(a domain.Assignment, pickDur time.Duration, now time.Time) error

	// CommitTour binds a whole multi-drop tour atomically, with ONE picking
	// reservation for the merged basket. It is separate from Commit rather than a
	// generalisation of it so the single-order path stays byte-identical: Greedy
	// and Batched must keep producing exactly the numbers already measured and
	// published, and a shared code path would put that at risk for no gain.
	CommitTour(t *domain.Tour, as []domain.Assignment, pickDur time.Duration, now time.Time) error

	RecordDecision(d domain.Decision)
}

// Policy decides which pending orders to assign, and when.
//
// Every policy is offered the full pending set on every tick. That is what lets
// an immediate policy and a batching policy share one interface: the difference
// between them is not what they are given but whether they choose to act now.
type Policy interface {
	Name() string
	Tick(eng *Engine, d Dispatcher, pending []*domain.Order, now time.Time) int
}

// assignmentFrom converts a winning candidate into a commitable assignment.
// PickingDoneAt is deliberately left zero: only Commit knows the queue position,
// and it fills the field when it reserves capacity.
func assignmentFrom(o domain.Order, cb domain.CostBreakdown, policy string, now time.Time) domain.Assignment {
	return domain.Assignment{
		OrderID:           o.ID,
		BranchID:          cb.BranchID,
		CourierID:         cb.CourierID,
		Policy:            policy,
		CreatedAt:         now,
		CourierAtBranchAt: now.Add(cb.ToBranch),
		ProjectedETA:      cb.ETA,
	}
}

// noCourierDecision records why an order was passed over when the fleet is fully
// committed. Without it those orders would have no audit trail at all, and the
// dashboard would show an unexplained gap.
func noCourierDecision(o domain.Order, policy string, now time.Time) domain.Decision {
	return domain.Decision{
		OrderID:   o.ID,
		Policy:    policy,
		DecidedAt: now,
		Evaluated: 0,
		Summary:   "Held: every courier is already carrying an order. Waiting for one to free up.",
	}
}
