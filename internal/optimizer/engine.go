package optimizer

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"marketpaket/internal/branchops"
	"marketpaket/internal/domain"
	"marketpaket/internal/inventory"
	"marketpaket/internal/routing"
)

// BranchState pairs a branch with its live picker queue.
type BranchState struct {
	Branch domain.Branch
	Queue  *branchops.Queue
}

// Engine scores candidates. It holds no mutable state, so the same instance
// serves every policy.
type Engine struct {
	Routes  routing.Provider
	Stock   inventory.Provider
	Picking branchops.PickingModel
	Weights Weights

	// ColdChain caps the delivery leg for temperature-sensitive baskets. Zero
	// (the default) leaves it unconstrained.
	ColdChain ColdChainLimits

	// Tours bounds multi-drop bundling and prices the doorstep. The zero value
	// disables bundling, which is what keeps ScoreTour's one-order case
	// identical to Score's.
	Tours TourLimits
}

func New(routes routing.Provider, stock inventory.Provider) *Engine {
	return &Engine{
		Routes:  routes,
		Stock:   stock,
		Picking: branchops.DefaultPickingModel(),
		Weights: DefaultWeights(),
	}
}

// Score evaluates one (branch, courier) pair for an order at time now.
//
// Hard constraints are checked first and short-circuit: an infeasible candidate
// records why and is not scored, so the elimination stays explainable without
// paying for routing lookups it does not need.
func (e *Engine) Score(o domain.Order, bs BranchState, c *domain.Courier, now time.Time) domain.CostBreakdown {
	cb := domain.CostBreakdown{
		BranchID:   bs.Branch.ID,
		BranchName: bs.Branch.Name,
		CourierID:  c.ID,
	}

	// --- hard constraints ---------------------------------------------------
	if !bs.Branch.OpenAt(now) {
		cb.Reject("branch_closed", fmt.Sprintf("%s is closed at %s",
			bs.Branch.Name, now.Format("15:04")))
		return cb
	}
	if !bs.Branch.Serves(o.Dest) {
		d := domain.HaversineM(bs.Branch.Loc, o.Dest)
		cb.Reject("out_of_service_zone", fmt.Sprintf("destination is %.1fkm away, %s serves %.1fkm",
			d/1000, bs.Branch.Name, bs.Branch.ServiceRadiusM/1000))
		return cb
	}
	if !bs.Branch.ColdCapability.CanHold(o.ColdTier()) {
		cb.Reject("cold_chain_capability", fmt.Sprintf(
			"basket needs %s handling, %s only has %s capability",
			o.ColdTier(), bs.Branch.Name, bs.Branch.ColdCapability))
		return cb
	}
	if c.MaxUnits > 0 && o.ItemCount() > c.MaxUnits {
		cb.Reject("vehicle_capacity", fmt.Sprintf(
			"basket needs %d units, courier %s (%s) carries at most %d",
			o.ItemCount(), c.ID, c.VehicleType, c.MaxUnits))
		return cb
	}
	if c.MaxRangeM > 0 {
		if d := domain.HaversineM(bs.Branch.Loc, o.Dest); d > c.MaxRangeM {
			cb.Reject("vehicle_range", fmt.Sprintf(
				"destination is %.1fkm from %s, courier %s (%s) only serves up to %.1fkm",
				d/1000, bs.Branch.Name, c.ID, c.VehicleType, c.MaxRangeM/1000))
			return cb
		}
	}
	if missing := e.Stock.Missing(bs.Branch.ID, o.SKUs()); len(missing) > 0 {
		names := make([]string, 0, len(missing))
		for _, s := range missing[:min(3, len(missing))] {
			names = append(names, e.Stock.Name(s))
		}
		detail := strings.Join(names, ", ")
		if len(missing) > 3 {
			detail += fmt.Sprintf(" (+%d more)", len(missing)-3)
		}
		cb.Reject("stock_missing", fmt.Sprintf("%s lacks %d item(s): %s",
			bs.Branch.Name, len(missing), detail))
		return cb
	}

	// --- timeline -----------------------------------------------------------
	pickDur := e.Picking.Duration(bs.Branch.BasePrepTime, len(o.Lines), o.ItemCount(), o.ColdTier())
	queueWait := bs.Queue.Wait(now)
	pickDone := now.Add(queueWait).Add(pickDur)

	toBranch, err := e.Routes.Route(c.Loc, bs.Branch.Loc, now)
	if err != nil {
		cb.Reject("routing_failed", fmt.Sprintf("courier->branch leg unavailable: %v", err))
		return cb
	}
	courierAt := now.Add(toBranch.Duration)

	// Picking and the ride to the branch happen in parallel: pickup is at the
	// later of the two, never their sum. Adding them is the single most common
	// modelling error here and it inflates every ETA.
	pickupAt := pickDone
	if courierAt.After(pickupAt) {
		pickupAt = courierAt
	}

	// Departure time matters: the customer leg is priced with the traffic in
	// force when the courier actually leaves, not when the order was placed.
	toCustomer, err := e.Routes.Route(bs.Branch.Loc, o.Dest, pickupAt)
	if err != nil {
		cb.Reject("routing_failed", fmt.Sprintf("branch->customer leg unavailable: %v", err))
		return cb
	}
	eta := pickupAt.Add(toCustomer.Duration)

	// Cold chain: the ride from branch to doorstep is what exposes the basket, so
	// the limit applies to that leg alone. Checked here rather than earlier
	// because it needs the customer leg, which is not known until now.
	if limit := e.ColdChain.For(o.ColdTier()); limit > 0 && toCustomer.Duration > limit {
		cb.Reject("cold_chain_time", fmt.Sprintf(
			"%s basket would ride %s from %s, over the %s limit",
			o.ColdTier(), toCustomer.Duration.Round(time.Second), bs.Branch.Name, limit))
		return cb
	}

	if eta.After(c.ShiftEnd) {
		cb.Reject("shift_end", fmt.Sprintf("courier %s goes off shift at %s, ETA is %s",
			c.ID, c.ShiftEnd.Format("15:04"), eta.Format("15:04")))
		return cb
	}

	cb.ETA = eta
	cb.Picking = pickDur
	cb.ToBranch = toBranch.Duration
	cb.ToCustomer = toCustomer.Duration
	cb.PromiseSlack = o.PromiseBy.Sub(eta)

	// --- soft costs ---------------------------------------------------------
	customerWait := eta.Sub(o.PlacedAt).Seconds()
	cb.Add("customer_wait", "s", customerWait, e.Weights.ETASec,
		fmt.Sprintf("delivery at %s, %.0f min after the order", eta.Format("15:04"), customerWait/60))

	if late := -cb.PromiseSlack.Seconds(); late > 0 {
		cb.Add("lateness", "s", late, e.Weights.LatenessSec,
			fmt.Sprintf("%.0f min past the %s promise", late/60, o.PromiseBy.Format("15:04")))
	}

	dist := toBranch.DistanceM + toCustomer.DistanceM
	cb.Add("courier_distance", "m", dist, e.Weights.motoAwareDistWeight(c.VehicleType),
		fmt.Sprintf("%.1f km ridden (%.1f to branch, %.1f to customer)",
			dist/1000, toBranch.DistanceM/1000, toCustomer.DistanceM/1000))

	if idle := pickDone.Sub(courierAt).Seconds(); idle > 0 {
		cb.Add("courier_idle", "s", idle, e.Weights.CourierIdleSec,
			fmt.Sprintf("courier waits %.0f min at %s for picking", idle/60, bs.Branch.Name))
	}

	util := bs.Queue.Utilisation(now)
	if util > 0 {
		note := fmt.Sprintf("%s is %.0f%% loaded (%d/%d pickers busy",
			bs.Branch.Name, util*100, bs.Queue.Busy(now), bs.Queue.Pickers())
		if d := bs.Queue.Depth(now); d > 0 {
			note += fmt.Sprintf(", %d queued", d)
		}
		cb.Add("branch_load", "frac", util, e.Weights.BranchLoad, note+")")
	}

	if queueWait > 0 {
		// Recorded for the UI, weight zero: the wait is already inside
		// customer_wait and must not be charged twice.
		cb.Add("queue_wait_info", "s", queueWait.Seconds(), 0,
			fmt.Sprintf("basket queues %.0f min before picking starts", queueWait.Minutes()))
	}

	return cb
}

// Candidates scores every (branch, courier) pair for an order and returns them
// sorted: feasible candidates by ascending score, then infeasible ones. The
// caller therefore reads the best option at index 0 and still has every
// rejection available to explain the choice.
func (e *Engine) Candidates(o domain.Order, branches []BranchState, couriers []*domain.Courier, now time.Time) []domain.CostBreakdown {
	out := make([]domain.CostBreakdown, 0, len(branches)*len(couriers))
	for _, bs := range branches {
		for _, c := range couriers {
			out = append(out, e.Score(o, bs, c, now))
		}
	}
	sortCandidates(out)
	return out
}

// sortCandidates orders feasible-then-infeasible, cheapest first. Ties break on
// branch then courier id so the ordering is total and the run stays reproducible.
func sortCandidates(cs []domain.CostBreakdown) {
	sort.SliceStable(cs, func(i, j int) bool {
		fi, fj := cs[i].Feasible(), cs[j].Feasible()
		if fi != fj {
			return fi
		}
		if fi && cs[i].Total != cs[j].Total {
			return cs[i].Total < cs[j].Total
		}
		if cs[i].BranchID != cs[j].BranchID {
			return cs[i].BranchID < cs[j].BranchID
		}
		return cs[i].CourierID < cs[j].CourierID
	})
}

// StructurallyServable reports whether ANY branch could ever fulfil this order,
// ignoring couriers, queues and timing entirely.
//
// It exists to keep the metrics honest. An order no branch stocks or covers is a
// catalogue or coverage problem, and counting it against the dispatcher would
// credit or blame a policy for something it cannot influence.
func (e *Engine) StructurallyServable(o domain.Order, branches []BranchState, refTime time.Time) (bool, string) {
	zoneFails, stockFails, coldFails, timeFails := 0, 0, 0, 0
	for _, bs := range branches {
		if !bs.Branch.Serves(o.Dest) {
			zoneFails++
			continue
		}
		if !bs.Branch.ColdCapability.CanHold(o.ColdTier()) {
			coldFails++
			continue
		}
		// A cold-chain time limit can make a basket unreachable from a branch no
		// matter how the fleet behaves, so servability has to account for it --
		// otherwise these become "dispatch timeout" and get blamed on the policy.
		if limit := e.ColdChain.For(o.ColdTier()); limit > 0 {
			if leg, err := e.Routes.Route(bs.Branch.Loc, o.Dest, refTime); err == nil && leg.Duration > limit {
				timeFails++
				continue
			}
		}
		if len(e.Stock.Missing(bs.Branch.ID, o.SKUs())) > 0 {
			stockFails++
			continue
		}
		return true, ""
	}
	switch {
	case zoneFails == len(branches):
		return false, "outside every branch service area"
	case coldFails > 0 && stockFails == 0 && zoneFails == 0 && timeFails == 0:
		return false, fmt.Sprintf("no reachable branch can handle %s goods", o.ColdTier())
	case timeFails > 0 && stockFails == 0 && zoneFails == 0 && coldFails == 0:
		return false, fmt.Sprintf("no branch is within the %s cold-chain limit for %s goods",
			e.ColdChain.For(o.ColdTier()), o.ColdTier())
	case stockFails > 0 && coldFails == 0 && zoneFails == 0:
		return false, "no branch carries the whole basket"
	default:
		return false, "every branch fails on the address, the temperature class, or the basket"
	}
}
