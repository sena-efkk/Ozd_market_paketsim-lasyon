package optimizer

import (
	"fmt"
	"time"

	"marketpaket/internal/domain"
)

// TourLimits bounds a multi-drop tour and prices the doorstep.
//
// Like ColdChainLimits, the zero value is OFF: bundling changes which
// candidates exist and therefore every measured number, so it has to be an
// explicit choice that gets re-measured rather than a silent default.
type TourLimits struct {
	// MaxStops caps orders per tour. 0 or 1 disables bundling entirely.
	//
	// Small on purpose. The permutation search is exact, so this is not a
	// performance cap -- it is a physical one: a scooter's box holds a few
	// baskets, and a customer eighth in line would be waiting past any promise
	// worth offering.
	MaxStops int

	// MaxUnits caps total basket units on board, standing in for bag capacity.
	//
	// Units rather than kilograms because Order carries no weight: adding a
	// WeightKg field would mean inventing a number per SKU with nothing to
	// calibrate it against, while ItemCount is already real data the picking
	// model uses.
	MaxUnits int

	// Handover is doorstep time per stop: find the door, buzz, hand over.
	//
	// This must not be zero. At zero, bundling looks free -- an extra stop
	// costs only the ride between two nearby addresses -- and the measurement
	// would overstate its benefit. It is the main term that makes a fourth stop
	// genuinely not worth it.
	Handover time.Duration
}

// DefaultTourLimits is the starting calibration for a scooter courier.
//
// MaxUnits is set against the observed basket distribution rather than picked
// round: sampleBasket yields a median near 11 units, so 45 binds at roughly
// three or four median baskets. A cap that never binds would be decoration, and
// one that binds on every pair would disable bundling while looking enabled.
func DefaultTourLimits() TourLimits {
	return TourLimits{
		MaxStops: 3,
		MaxUnits: 45,
		Handover: 2 * time.Minute,
	}
}

// Enabled reports whether tours may hold more than one order.
func (t TourLimits) Enabled() bool { return t.MaxStops > 1 }

func (t TourLimits) String() string {
	if !t.Enabled() {
		return "off"
	}
	return fmt.Sprintf("maxStops=%d maxUnits=%d handover=%s", t.MaxStops, t.MaxUnits, t.Handover)
}

// maxBruteForceStops is a backstop on the exact search, not the operational
// limit -- MaxStops is that. 6 stops is 720 orderings, still microseconds; the
// guard exists so a future caller raising MaxStops cannot silently turn an
// exact search into a factorial blow-up.
const maxBruteForceStops = 6

// TourPlan is one scored, sequenced multi-drop trip.
//
// Sequence and ETAs are parallel: ETAs[i] is when Sequence[i] is handed over.
type TourPlan struct {
	Cost     domain.CostBreakdown `json:"cost"`
	Sequence []string             `json:"sequence"`
	ETAs     []time.Time          `json:"etas"`

	PickupAt  time.Time     `json:"pickupAt"`
	Picking   time.Duration `json:"picking"`
	DistanceM float64       `json:"distanceM"`

	// Permutations is how many orderings were evaluated to pick this one. Kept
	// so a claim of optimality is checkable rather than asserted: for k stops it
	// must equal k!, and anything less means the search was truncated.
	Permutations int `json:"permutations"`
}

// Feasible reports whether this plan breached no hard constraint.
func (p TourPlan) Feasible() bool { return p.Cost.Feasible() }

// Len is the number of stops on the tour.
func (p TourPlan) Len() int { return len(p.Sequence) }

// CostPerOrder normalises the tour's total by stop count. DIAGNOSTIC ONLY --
// it is not a valid key for choosing between bundles, and the reason is worth
// stating because it is counter-intuitive and a test pins it down
// (TestBundlingRaisesPerOrderCostButCutsDistance).
//
// Bundling makes customers wait LONGER, not shorter. Three clustered orders on
// one tour see the second and third customer wait through every earlier ride
// and handover, so cost per order goes UP against the same three orders each
// carried by their own courier. What bundling actually buys is fleet capacity:
// the same three orders cost roughly a third of the delivery distance and one
// courier-trip instead of three.
//
// So a selection that minimises this quantity will always prefer singletons,
// and it will be right to -- as long as there is a spare courier for every
// order. The moment there is not, the orders left behind pay a full batching
// window of delay, and that cost is invisible to any per-bundle figure. Pricing
// it is a selection-layer concern (a deferral credit per order covered), not
// something this function can express. Faz 3 owns that; using this as the
// matrix value would quietly disable bundling while looking enabled.
func (p TourPlan) CostPerOrder() float64 {
	if len(p.Sequence) == 0 {
		return Infeasible
	}
	return p.Cost.Total / float64(len(p.Sequence))
}

// ScoreTour finds the cheapest delivery sequence for a bundle of orders picked
// at one branch and carried by one courier.
//
// The sequence is found by evaluating EVERY ordering and keeping the best, so
// the result is exactly optimal for the given cost function -- no heuristic, no
// local optimum. At MaxStops of 3 that is six orderings; a 2-opt or
// nearest-neighbour heuristic here would add approximation error to save
// nothing measurable.
//
// The objective is deliberately the project's existing cost function, NOT tour
// distance. Minimum-distance sequencing systematically sacrifices the last stop:
// with two customers a minute apart, one of whom is nearly out of promise time,
// the shorter tour and the tour that keeps the promise are different tours.
// Weights already prices that trade (lateness at 4x plain waiting), and
// reusing it keeps a bundled run comparable with a single-order run instead of
// optimising a quantity nothing else in the system is judged on.
func (e *Engine) ScoreTour(orders []domain.Order, bs BranchState, c *domain.Courier, now time.Time) TourPlan {
	plan := TourPlan{Cost: domain.CostBreakdown{
		BranchID:   bs.Branch.ID,
		BranchName: bs.Branch.Name,
		CourierID:  c.ID,
	}}
	if len(orders) == 0 {
		plan.Cost.Reject("empty_tour", "a tour needs at least one order")
		return plan
	}
	for _, o := range orders {
		plan.Sequence = append(plan.Sequence, o.ID)
	}

	// --- bundle-level hard constraints --------------------------------------
	//
	// Checked against the MERGED basket before any routing, for the same reason
	// Score checks its own hard rules first: an impossible bundle must be
	// explainable without paying for the lookups it cannot use.
	if !bs.Branch.OpenAt(now) {
		plan.Cost.Reject("branch_closed", fmt.Sprintf("%s is closed at %s",
			bs.Branch.Name, now.Format("15:04")))
		return plan
	}
	if e.Tours.MaxStops > 0 && len(orders) > e.Tours.MaxStops {
		plan.Cost.Reject("tour_max_stops", fmt.Sprintf("%d stops exceeds the %d-stop limit",
			len(orders), e.Tours.MaxStops))
		return plan
	}

	units, lines, tier := 0, 0, domain.ColdNone
	var skus []string
	for _, o := range orders {
		units += o.ItemCount()
		lines += len(o.Lines)
		if t := o.ColdTier(); t > tier {
			tier = t
		}
		skus = append(skus, o.SKUs()...)
		d := domain.HaversineM(bs.Branch.Loc, o.Dest)
		if !bs.Branch.Serves(o.Dest) {
			plan.Cost.Reject("out_of_service_zone", fmt.Sprintf(
				"%s is %.1fkm away, %s serves %.1fkm", o.ID, d/1000, bs.Branch.Name,
				bs.Branch.ServiceRadiusM/1000))
			return plan
		}
		// Same hard cutoff as Score's -- checked per stop, since a tour's
		// courier still rides from the branch out to EACH destination's
		// neighbourhood, not just the merged basket's weight.
		if c.MaxRangeM > 0 && d > c.MaxRangeM {
			plan.Cost.Reject("vehicle_range", fmt.Sprintf(
				"%s is %.1fkm from %s, courier %s (%s) only serves up to %.1fkm",
				o.ID, d/1000, bs.Branch.Name, c.ID, c.VehicleType, c.MaxRangeM/1000))
			return plan
		}
	}
	if e.Tours.MaxUnits > 0 && units > e.Tours.MaxUnits {
		plan.Cost.Reject("tour_capacity", fmt.Sprintf("%d units across %d baskets exceeds the %d-unit bag capacity",
			units, len(orders), e.Tours.MaxUnits))
		return plan
	}
	// Courier-specific on top of the fleet-wide tour_capacity above: independent
	// checks, same as cold_chain_capability below being checked at both Score
	// and ScoreTour. A single small-capacity courier can bind well below the
	// fleet-wide MaxUnits ceiling.
	if c.MaxUnits > 0 && units > c.MaxUnits {
		plan.Cost.Reject("vehicle_capacity", fmt.Sprintf(
			"%d units across %d baskets exceeds courier %s's (%s) %d-unit capacity",
			units, len(orders), c.ID, c.VehicleType, c.MaxUnits))
		return plan
	}
	// The strictest tier in the merged basket governs: one frozen item in one of
	// three baskets means the whole pickup needs freezer handling.
	if !bs.Branch.ColdCapability.CanHold(tier) {
		plan.Cost.Reject("cold_chain_capability", fmt.Sprintf(
			"bundle needs %s handling, %s only has %s capability",
			tier, bs.Branch.Name, bs.Branch.ColdCapability))
		return plan
	}
	if missing := e.Stock.Missing(bs.Branch.ID, skus); len(missing) > 0 {
		plan.Cost.Reject("stock_missing", fmt.Sprintf("%s lacks %d item(s) across the bundle",
			bs.Branch.Name, len(missing)))
		return plan
	}

	// --- shared prefix: one pickup for the whole bundle ---------------------
	//
	// BasePrepTime is charged ONCE, not per order. That is an assumption which
	// FAVOURS bundling and is called out here so it can be argued with: it
	// models one cart and one intake at the counter. The per-line and per-unit
	// costs are already additive across the merged basket, so the walking
	// saving is counted properly either way; what is amortised here is only the
	// fixed overhead. If real picking logs show bagging dominates that
	// overhead, this becomes per-order and bundling gets measurably worse.
	pickDur := e.Picking.Duration(bs.Branch.BasePrepTime, lines, units, tier)
	queueWait := bs.Queue.Wait(now)
	pickDone := now.Add(queueWait).Add(pickDur)

	toBranch, err := e.Routes.Route(c.Loc, bs.Branch.Loc, now)
	if err != nil {
		plan.Cost.Reject("routing_failed", fmt.Sprintf("courier->branch leg unavailable: %v", err))
		return plan
	}
	courierAt := now.Add(toBranch.Duration)

	// Picking and the ride to the branch run in parallel; pickup is the later of
	// the two, never their sum.
	pickupAt := pickDone
	if courierAt.After(pickupAt) {
		pickupAt = courierAt
	}

	// --- exact search over delivery orderings -------------------------------
	if len(orders) > maxBruteForceStops {
		plan.Cost.Reject("tour_too_large_to_solve", fmt.Sprintf(
			"%d stops exceeds the %d-stop exact-search backstop", len(orders), maxBruteForceStops))
		return plan
	}

	perms := permutations(len(orders))
	var best *tourWalk
	var firstFail *tourWalk
	for _, perm := range perms {
		w := e.walkTour(orders, perm, bs, c, pickupAt)
		if !w.feasible() {
			if firstFail == nil {
				fw := w
				firstFail = &fw
			}
			continue
		}
		if best == nil || w.cost < best.cost {
			bw := w
			best = &bw
		}
	}

	if best == nil {
		// Every ordering failed. Report the first one's violation rather than a
		// bare "infeasible": with cumulative cold chain the reason is usually
		// specific and actionable ("frozen basket would ride 41m as the last of
		// three stops"), and losing it would make the rejection unexplainable.
		plan.Cost.Violations = firstFail.violations
		plan.Permutations = len(perms)
		return plan
	}

	// --- costs, on the winning ordering -------------------------------------
	plan.Permutations = len(perms)
	plan.PickupAt = pickupAt
	plan.Picking = pickDur
	plan.DistanceM = toBranch.DistanceM + best.distanceM
	plan.Sequence = make([]string, len(orders))
	plan.ETAs = make([]time.Time, len(orders))
	for i, idx := range best.perm {
		plan.Sequence[i] = orders[idx].ID
		plan.ETAs[i] = best.etas[i]
	}

	last := best.etas[len(best.etas)-1]
	plan.Cost.ETA = last
	plan.Cost.Picking = pickDur
	plan.Cost.ToBranch = toBranch.Duration
	plan.Cost.ToCustomer = last.Sub(pickupAt)
	// PromiseSlack is the TIGHTEST slack on the tour, not the last stop's. On a
	// one-stop tour the two are identical, so this keeps the field's meaning
	// unchanged for single orders while making it the useful number for a
	// bundle: the stop closest to breaching is what decides whether the tour is
	// safe to dispatch.
	plan.Cost.PromiseSlack = best.tightestSlack

	var totalWait, totalLate float64
	waitNote := make([]string, 0, len(orders))
	for i, idx := range best.perm {
		o := orders[idx]
		w := best.etas[i].Sub(o.PlacedAt).Seconds()
		totalWait += w
		if late := best.etas[i].Sub(o.PromiseBy).Seconds(); late > 0 {
			totalLate += late
		}
		waitNote = append(waitNote, fmt.Sprintf("%s %.0fm", o.ID, w/60))
	}

	stopWord := "stop"
	if len(orders) > 1 {
		stopWord = "stops"
	}
	plan.Cost.Add("customer_wait", "s", totalWait, e.Weights.ETASec,
		fmt.Sprintf("%d %s, summed wait %.0f min (%s)",
			len(orders), stopWord, totalWait/60, joinShort(waitNote)))

	if totalLate > 0 {
		plan.Cost.Add("lateness", "s", totalLate, e.Weights.LatenessSec,
			fmt.Sprintf("%.0f min of promise breach across the tour", totalLate/60))
	}

	plan.Cost.Add("courier_distance", "m", plan.DistanceM, e.Weights.motoAwareDistWeight(c.VehicleType),
		fmt.Sprintf("%.1f km ridden (%.1f to branch, %.1f delivering %d %s)",
			plan.DistanceM/1000, toBranch.DistanceM/1000, best.distanceM/1000, len(orders), stopWord))

	if idle := pickDone.Sub(courierAt).Seconds(); idle > 0 {
		plan.Cost.Add("courier_idle", "s", idle, e.Weights.CourierIdleSec,
			fmt.Sprintf("courier waits %.0f min at %s for picking", idle/60, bs.Branch.Name))
	}

	if util := bs.Queue.Utilisation(now); util > 0 {
		plan.Cost.Add("branch_load", "frac", util, e.Weights.BranchLoad,
			fmt.Sprintf("%s is %.0f%% loaded (%d/%d pickers busy)",
				bs.Branch.Name, util*100, bs.Queue.Busy(now), bs.Queue.Pickers()))
	}

	if queueWait > 0 {
		plan.Cost.Add("queue_wait_info", "s", queueWait.Seconds(), 0,
			fmt.Sprintf("bundle queues %.0f min before picking starts", queueWait.Minutes()))
	}

	// Weight zero: handover time already delays every ETA and is therefore
	// inside customer_wait. Charging it again would double-count the one term
	// that decides whether an extra stop is worth it. Recorded because a
	// reviewer asking "how much of this wait is doorsteps" must be able to see
	// it, same reasoning as queue_wait_info.
	if e.Tours.Handover > 0 {
		total := time.Duration(len(orders)) * e.Tours.Handover
		plan.Cost.Add("handover_info", "s", total.Seconds(), 0,
			fmt.Sprintf("%d doorstep handovers at %s each", len(orders), e.Tours.Handover))
	}

	return plan
}

// tourWalk is one ordering, walked.
type tourWalk struct {
	perm          []int
	etas          []time.Time // parallel to perm
	distanceM     float64
	cost          float64 // distance+wait proxy used only to rank orderings
	tightestSlack time.Duration
	violations    []domain.Violation
}

func (w tourWalk) feasible() bool { return len(w.violations) == 0 }

// walkTour rides one ordering from the branch through every doorstep.
//
// It ranks orderings on the same quantities the final cost uses (summed
// customer wait, summed lateness, tour distance) rather than on distance alone,
// so the ordering chosen here is the one that also wins on the full breakdown.
func (e *Engine) walkTour(orders []domain.Order, perm []int, bs BranchState,
	c *domain.Courier, pickupAt time.Time) tourWalk {

	w := tourWalk{perm: perm, etas: make([]time.Time, len(perm))}

	at := pickupAt
	from := bs.Branch.Loc
	var wait, late float64

	for i, idx := range perm {
		o := orders[idx]
		leg, err := e.Routes.Route(from, o.Dest, at)
		if err != nil {
			w.violations = append(w.violations, domain.Violation{
				Rule:   "routing_failed",
				Detail: fmt.Sprintf("leg to %s unavailable: %v", o.ID, err),
			})
			return w
		}
		arrive := at.Add(leg.Duration)
		// Delivered when the handover completes, not on arrival: the basket is
		// not the customer's until it is handed over, and applying it uniformly
		// avoids special-casing the last stop.
		done := arrive.Add(e.Tours.Handover)

		// Cold chain, cumulatively. This is the constraint multi-drop actually
		// stresses: a frozen basket delivered last rides the whole tour,
		// including time spent standing at earlier doorsteps handing over
		// somebody else's order. Measured from pickup, matching the single-order
		// rule, which is why a bundle can be feasible in one ordering and not in
		// another -- and why the search has to check it per ordering rather than
		// once up front.
		if limit := e.ColdChain.For(o.ColdTier()); limit > 0 {
			if ride := done.Sub(pickupAt); ride > limit {
				w.violations = append(w.violations, domain.Violation{
					Rule: "cold_chain_time",
					Detail: fmt.Sprintf("%s (%s) would ride %s as stop %d of %d, over the %s limit",
						o.ID, o.ColdTier(), ride.Round(time.Second), i+1, len(perm), limit),
				})
				return w
			}
		}

		w.etas[i] = done
		w.distanceM += leg.DistanceM
		wait += done.Sub(o.PlacedAt).Seconds()
		if l := done.Sub(o.PromiseBy).Seconds(); l > 0 {
			late += l
		}
		if slack := o.PromiseBy.Sub(done); i == 0 || slack < w.tightestSlack {
			w.tightestSlack = slack
		}

		at = done
		from = o.Dest
	}

	if at.After(c.ShiftEnd) {
		w.violations = append(w.violations, domain.Violation{
			Rule: "shift_end",
			Detail: fmt.Sprintf("courier %s goes off shift at %s, tour ends %s",
				c.ID, c.ShiftEnd.Format("15:04"), at.Format("15:04")),
		})
		return w
	}

	w.cost = wait*e.Weights.ETASec + late*e.Weights.LatenessSec + w.distanceM*e.Weights.CourierDistM
	return w
}

// permutations returns every ordering of 0..n-1.
//
// Order of generation is deterministic, which matters: two orderings can tie on
// cost, and a run has to be reproducible from its seed alone.
func permutations(n int) [][]int {
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	var out [][]int
	var rec func(k int)
	rec = func(k int) {
		if k == n {
			cp := make([]int, n)
			copy(cp, idx)
			out = append(out, cp)
			return
		}
		for i := k; i < n; i++ {
			idx[k], idx[i] = idx[i], idx[k]
			rec(k + 1)
			idx[k], idx[i] = idx[i], idx[k]
		}
	}
	rec(0)
	return out
}

// joinShort renders a short note list, truncating so one explanation line
// cannot grow without bound as MaxStops rises.
func joinShort(parts []string) string {
	const keep = 3
	if len(parts) <= keep {
		return joinComma(parts)
	}
	return joinComma(parts[:keep]) + fmt.Sprintf(", +%d more", len(parts)-keep)
}

func joinComma(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += ", "
		}
		out += p
	}
	return out
}
