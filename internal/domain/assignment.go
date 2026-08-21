package domain

import "time"

// Assignment binds an order to a branch and a courier, with the timings the
// decision was based on. Comparing these projections against what the simulator
// actually observes is how the cost model gets validated.
type Assignment struct {
	OrderID   string `json:"orderId"`
	BranchID  string `json:"branchId"`
	CourierID string `json:"courierId"`
	Policy    string `json:"policy"`

	CreatedAt time.Time `json:"createdAt"`

	// PickingDoneAt is when the branch is projected to finish picking, and
	// CourierAtBranchAt when the courier is projected to arrive. Pickup happens
	// at the later of the two -- these run in parallel, they do not add up.
	PickingDoneAt     time.Time `json:"pickingDoneAt"`
	CourierAtBranchAt time.Time `json:"courierAtBranchAt"`

	// ProjectedETA is the delivery time promised by the cost model.
	ProjectedETA time.Time `json:"projectedEta"`

	// PickDuration is the hands-on picking estimate this assignment reserved.
	// Stored so queue wait can be recovered afterwards as
	// PickingDoneAt - CreatedAt - PickDuration.
	PickDuration time.Duration `json:"pickDuration"`
}

// PickupAt is when the courier can actually leave the branch.
func (a Assignment) PickupAt() time.Time {
	if a.CourierAtBranchAt.After(a.PickingDoneAt) {
		return a.CourierAtBranchAt
	}
	return a.PickingDoneAt
}

// CourierWait is dead time the courier spends waiting on picking.
func (a Assignment) CourierWait() time.Duration {
	if d := a.PickingDoneAt.Sub(a.CourierAtBranchAt); d > 0 {
		return d
	}
	return 0
}

// BranchWait is dead time the picked basket spends waiting on the courier.
func (a Assignment) BranchWait() time.Duration {
	if d := a.CourierAtBranchAt.Sub(a.PickingDoneAt); d > 0 {
		return d
	}
	return 0
}
