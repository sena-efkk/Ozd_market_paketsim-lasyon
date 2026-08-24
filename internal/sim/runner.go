package sim

import (
	"fmt"
	"time"

	"marketpaket/internal/domain"
	"marketpaket/internal/obs"
	"marketpaket/internal/optimizer"
	"marketpaket/internal/routing"
)

// DefaultTick is the simulation step. One second of simulated time per step is
// fine enough that a courier never overshoots a destination by a meaningful
// distance, and coarse enough that a full day runs in well under a second.
const DefaultTick = time.Second

// DropAfter is how long past its promise an unassigned order is abandoned.
// Without a cut-off, an order nobody can serve stays pending forever and
// silently inflates the pending queue for the rest of the run.
const DropAfter = 30 * time.Minute

// Runner advances the world one tick at a time.
//
// It owns every state transition, which is what lets the World stay free of
// scheduling logic and keeps the single-writer rule true.
type Runner struct {
	Clock  *Virtual
	World  *World
	Engine *optimizer.Engine
	Policy optimizer.Policy
	Demand *Demand
	Routes routing.Provider

	legs map[string]*leg

	// handoverUntil is when a courier in CourierAtCustomer may finish the
	// doorstep and move on. Keyed like legs, and for the same reason: courier
	// id, cleared on completion.
	handoverUntil map[string]time.Time

	nextArrival time.Time
	spawned     int
	assigned    int
	delivered   int
	dropped     int
	unservable  int
	timedOut    int
}

// NewRunner wires a scenario. The first arrival is scheduled immediately so the
// order stream depends only on the seed, not on when the loop starts.
func NewRunner(clock *Virtual, w *World, eng *optimizer.Engine, p optimizer.Policy,
	dem *Demand, routes routing.Provider) *Runner {
	r := &Runner{
		Clock: clock, World: w, Engine: eng, Policy: p, Demand: dem, Routes: routes,
		legs:          make(map[string]*leg),
		handoverUntil: make(map[string]time.Time),
	}
	now := clock.Now()
	r.nextArrival = now.Add(dem.NextInterval(now))
	return r
}

// Tick advances the world by one clock step.
//
// Order matters: arrivals land first so the policy sees them this tick, then the
// policy assigns, then couriers move on the assignments that now exist. Moving
// couriers before assigning would delay every dispatch by a full tick.
func (r *Runner) Tick() {
	now := r.Clock.Now()

	r.spawnArrivals(now)
	r.assigned += r.Policy.Tick(r.Engine, dispatchView{r.World}, r.World.PendingOrders(), now)
	r.moveCouriers(now)
	r.expireStale(now)

	r.Clock.Tick()
}

// Run advances until the clock passes until.
func (r *Runner) Run(until time.Time) {
	for r.Clock.Now().Before(until) {
		r.Tick()
	}
}

// Stats reports run counters.
func (r *Runner) Stats() (spawned, assigned, delivered, dropped int) {
	return r.spawned, r.assigned, r.delivered, r.dropped
}

// DropBreakdown splits dropped orders into those no branch could serve and those
// the dispatcher merely failed to reach in time.
func (r *Runner) DropBreakdown() (unservable, timedOut int) {
	return r.unservable, r.timedOut
}

// LegProgress is a courier's live movement, shaped for a dashboard rather than
// for the optimizer.
//
// Travelled and Remaining are pre-split halves of the route, each drawable as a
// continuous line and sharing the courier's current position, so the client
// never has to reimplement the polyline arithmetic.
type LegProgress struct {
	Travelled   []domain.Point `json:"travelled"`
	Remaining   []domain.Point `json:"remaining"`
	Progress    float64        `json:"progress"` // 0..1 of elapsed travel time
	RemainingM  float64        `json:"remainingM"`
	RemainingTo time.Duration  `json:"remainingTo"`
	Destination domain.Point   `json:"destination"`
	Kind        string         `json:"kind"`              // to_branch | to_customer | returning
	OrderID     string         `json:"orderId,omitempty"` // empty while returning
}

// legKinds maps a courier state to the label for the leg it implies. States not
// listed here have no leg in flight.
var legKinds = map[domain.CourierState]string{
	domain.CourierToBranch:   "to_branch",
	domain.CourierToCustomer: "to_customer",
	domain.CourierReturning:  "returning",
}

// CourierLeg reports a courier's movement along its current route. The second
// result is false when the courier is not travelling -- idle, waiting at a
// branch, or off shift.
//
// Read-only: it neither advances the leg nor touches simulation state, so the
// dashboard can poll it without perturbing a run.
func (r *Runner) CourierLeg(courierID string, now time.Time) (LegProgress, bool) {
	c, ok := r.World.Courier(courierID)
	if !ok {
		return LegProgress{}, false
	}
	kind, travelling := legKinds[c.State]
	if !travelling {
		return LegProgress{}, false
	}
	l, ok := r.legs[courierID]
	if !ok {
		return LegProgress{}, false
	}

	f := l.progress(now)
	travelled, remaining := l.path.Split(f)
	lp := LegProgress{
		Travelled:   travelled,
		Remaining:   remaining,
		Progress:    f,
		RemainingM:  l.distM * (1 - f),
		RemainingTo: time.Duration(float64(l.dur) * (1 - f)),
		Destination: l.to,
		Kind:        kind,
	}
	if kind != "returning" {
		lp.OrderID = c.AssignmentID
	}
	return lp, true
}

// CompleteCurrentStop lets an external caller -- the courier-facing panel's
// "Teslim Ettim" button -- mark the courier's current stop finished right now,
// rather than waiting for the virtual clock or the modelled handover timer to
// catch up. That timer exists to price a cost the SIMULATED clock would
// otherwise skip; a real confirmation from the "courier" IS that handover
// completing, so there is nothing left to wait out once it arrives.
//
// Only valid while the courier is actually carrying something to a customer
// (CourierToCustomer: still riding, or CourierAtCustomer: already arrived,
// mid handover-wait). Confirming a delivery while riding to a BRANCH, or with
// no assignment at all, is not a real action, and returns an error rather than
// silently doing something a caller did not ask for.
func (r *Runner) CompleteCurrentStop(courierID string, now time.Time) error {
	c, ok := r.World.Courier(courierID)
	if !ok {
		return fmt.Errorf("runner: unknown courier %q", courierID)
	}
	switch c.State {
	case domain.CourierToCustomer:
		// Confirmed early, mid-ride: credit the remaining distance and place the
		// courier exactly where arrival would have, so DistanceM and Loc stay
		// consistent with a courier who actually covered the route rather than
		// one who teleported.
		if l, ok := r.legs[c.ID]; ok {
			c.Loc = l.path.At(1)
			if d := l.distM - l.movedM; d > 0 {
				c.DistanceM += d
			}
			delete(r.legs, c.ID)
		}
	case domain.CourierAtCustomer:
		delete(r.handoverUntil, c.ID)
	default:
		return fmt.Errorf("runner: courier %s is %s, not delivering anything to confirm", c.ID, c.State)
	}
	r.finalizeDelivery(c, now)
	return nil
}

// StartBreak takes a courier off dispatch until it explicitly ends the break
// (EndBreak) -- a real courier does not work 24/7, and this is the courier
// panel's own "Molaya Çık" button.
//
// Only valid from CourierIdle: a courier already mid-tour cannot walk off a
// delivery, and one already on a break or off shift has nothing to start.
// CourierOnBreak is excluded from CourierState.Available(), so the instant
// this returns, no policy's Tick will consider this courier for a new order --
// no change to AvailableCouriers or any policy was needed for that guarantee,
// it falls out of the existing Available() check for free.
func (r *Runner) StartBreak(courierID string, now time.Time) error {
	c, ok := r.World.Courier(courierID)
	if !ok {
		return fmt.Errorf("runner: unknown courier %q", courierID)
	}
	if c.State != domain.CourierIdle {
		return fmt.Errorf("runner: courier %s is %s, can only start a break while idle", c.ID, c.State)
	}
	c.State = domain.CourierOnBreak
	r.World.log.Info("courier started a break",
		obs.KeyEvent, "courier.break_started",
		obs.KeyCourierID, c.ID,
		obs.SimTime(now),
	)
	return nil
}

// EndBreak returns a courier to CourierIdle, making it dispatchable again on
// the very next tick -- the courier panel's own "Molayı Bitir" button.
func (r *Runner) EndBreak(courierID string, now time.Time) error {
	c, ok := r.World.Courier(courierID)
	if !ok {
		return fmt.Errorf("runner: unknown courier %q", courierID)
	}
	if c.State != domain.CourierOnBreak {
		return fmt.Errorf("runner: courier %s is %s, not on a break to end", c.ID, c.State)
	}
	c.State = domain.CourierIdle
	r.World.log.Info("courier ended a break",
		obs.KeyEvent, "courier.break_ended",
		obs.KeyCourierID, c.ID,
		obs.SimTime(now),
	)
	return nil
}

func (r *Runner) spawnArrivals(now time.Time) {
	// A loop, not an if: at high simulated speed several arrivals can fall
	// inside one tick, and dropping the extras would quietly reduce the load.
	for !r.nextArrival.After(now) {
		o := r.Demand.Order(r.nextArrival)
		r.World.AddOrder(o)
		r.spawned++
		r.nextArrival = r.nextArrival.Add(r.Demand.NextInterval(r.nextArrival))
	}
}

func (r *Runner) moveCouriers(now time.Time) {
	for _, c := range r.World.Couriers() {
		switch c.State {
		case domain.CourierToBranch:
			r.driveToBranch(c, now)
		case domain.CourierAtBranch:
			r.waitForPicking(c, now)
		case domain.CourierToCustomer:
			r.driveToCustomer(c, now)
		case domain.CourierAtCustomer:
			r.waitForHandover(c, now)
		case domain.CourierReturning:
			r.driveHome(c, now)
		case domain.CourierIdle, domain.CourierOnBreak:
			// A break does not pause the shift clock -- if it ends mid-break,
			// the courier goes off shift exactly as an idle one would, rather
			// than waiting forever for a manual "molayı bitir" that shift end
			// has already made moot.
			if !now.Before(c.ShiftEnd) {
				c.State = domain.CourierOffShift
			}
		}
	}
}

func (r *Runner) driveToBranch(c *domain.Courier, now time.Time) {
	a, ok := r.World.Assignment(c.AssignmentID)
	if !ok {
		c.State = domain.CourierIdle
		return
	}
	b, ok := r.World.Branch(a.BranchID)
	if !ok {
		c.State = domain.CourierIdle
		return
	}
	l := r.legFor(c, b.Loc, now)
	l.advance(c, now)
	if l.arrived(now) {
		delete(r.legs, c.ID)
		c.Loc = b.Loc
		c.State = domain.CourierAtBranch
		// On a tour every basket is picked as one merged basket, so every order
		// on it enters picking together -- not just the current stop's.
		for _, id := range r.tourOrderIDs(c, a.OrderID) {
			if o, ok := r.World.Order(id); ok {
				o.Status = domain.OrderPicking
			}
		}
		if o, ok := r.World.Order(a.OrderID); ok {
			r.World.log.Info("courier at branch, picking",
				obs.KeyEvent, obs.EventOrderPicking,
				obs.KeyOrderID, o.ID,
				obs.KeyBranchID, a.BranchID,
				obs.KeyCourierID, c.ID,
				obs.SimTime(now),
				"basketReadyAt", a.PickingDoneAt.Format("15:04:05"),
				"courierWaitSec", int(a.CourierWait().Seconds()),
			)
		}
	}
}

func (r *Runner) waitForPicking(c *domain.Courier, now time.Time) {
	a, ok := r.World.Assignment(c.AssignmentID)
	if !ok {
		c.State = domain.CourierIdle
		return
	}
	if now.Before(a.PickingDoneAt) {
		return // basket not ready; this is the idle time the cost model charges
	}
	r.finalizePickup(c, a, now)
}

// finalizePickup departs the branch: every basket on the tour becomes
// in-transit at once (the courier loads them all in one trip), the courier
// heads for its first customer, and the branch leg is cleared. Shared by the
// automatic path (waitForPicking, once the virtual clock passes
// a.PickingDoneAt) and the courier-confirmed one (ConfirmPickup) for the same
// reason finalizeDelivery is shared below: one real action and one simulated
// timer both end at the same state, and duplicating the transition between
// them is exactly how the two would eventually drift.
func (r *Runner) finalizePickup(c *domain.Courier, a *domain.Assignment, now time.Time) {
	o, ok := r.World.Order(a.OrderID)
	if !ok {
		c.State = domain.CourierIdle
		return
	}
	// The courier loads every basket on the tour in one go, so all of them are
	// in transit from this moment -- including the ones whose doorstep is third.
	// Leaving the later stops in "picking" would understate exposure time and
	// make the dashboard show baskets still being picked while they ride.
	for _, id := range r.tourOrderIDs(c, a.OrderID) {
		if to, ok := r.World.Order(id); ok {
			to.PickedUpAt = now
			to.Status = domain.OrderInTransit
		}
	}
	c.State = domain.CourierToCustomer
	delete(r.legs, c.ID)
	r.World.log.Info("order picked up",
		obs.KeyEvent, obs.EventOrderPickedUp,
		obs.KeyOrderID, o.ID,
		obs.KeyBranchID, a.BranchID,
		obs.KeyCourierID, c.ID,
		obs.SimTime(now),
		"atBranchSec", int(now.Sub(a.CourierAtBranchAt).Seconds()),
	)
}

// ConfirmPickup lets the courier-facing panel's "Siparişleri Aldım, Yola
// Çıkıyorum" button depart the branch the instant the courier taps it, rather
// than waiting for the next tick to notice the virtual clock passed
// a.PickingDoneAt -- the same relationship CompleteCurrentStop has to the
// automatic arrival/handover path, mirrored for the OTHER end of a trip.
//
// It only succeeds once picking is genuinely done (now >= PickingDoneAt): a
// courier cannot depart with a basket that is not physically packed yet, no
// matter how eagerly the button is tapped. If the courier never taps it at
// all, waitForPicking still fires on its own the moment picking finishes --
// this is a shortcut, never a requirement, so cmd/sim's fully automatic,
// unattended measurement runs are completely unaffected by this existing.
func (r *Runner) ConfirmPickup(courierID string, now time.Time) error {
	c, ok := r.World.Courier(courierID)
	if !ok {
		return fmt.Errorf("runner: unknown courier %q", courierID)
	}
	if c.State != domain.CourierAtBranch {
		return fmt.Errorf("runner: courier %s is %s, not waiting at a branch to confirm pickup", c.ID, c.State)
	}
	a, ok := r.World.Assignment(c.AssignmentID)
	if !ok {
		return fmt.Errorf("runner: courier %s has no active assignment", c.ID)
	}
	if now.Before(a.PickingDoneAt) {
		return fmt.Errorf("runner: basket not ready yet, %s remaining",
			a.PickingDoneAt.Sub(now).Round(time.Second))
	}
	r.finalizePickup(c, a, now)
	return nil
}

func (r *Runner) driveToCustomer(c *domain.Courier, now time.Time) {
	_, o, ok := r.currentAssignment(c)
	if !ok {
		c.State = domain.CourierIdle
		return
	}
	l := r.legFor(c, o.Dest, now)
	l.advance(c, now)
	if !l.arrived(now) {
		return
	}
	delete(r.legs, c.ID)
	c.Loc = o.Dest

	// Handover -- the doorstep time ScoreTour/walkTour already charged into
	// every ETA (tour.go: "done := arrive.Add(e.Tours.Handover)") -- must
	// actually elapse here, or the simulator delivers faster than the cost
	// model that dispatched it assumed, and every timing metric this policy
	// is measured on is quietly optimistic. Zero (Greedy/Batched, and Bundled
	// before this field existed) skips the wait entirely: the exact same
	// immediate finalize as before, so those policies' published numbers do
	// not move by a tick.
	if r.Engine.Tours.Handover <= 0 {
		r.finalizeDelivery(c, now)
		return
	}
	c.State = domain.CourierAtCustomer
	r.handoverUntil[c.ID] = now.Add(r.Engine.Tours.Handover)
}

// waitForHandover holds a courier at the doorstep until the modelled handover
// time elapses, mirroring waitForPicking's wait at the branch.
func (r *Runner) waitForHandover(c *domain.Courier, now time.Time) {
	until, ok := r.handoverUntil[c.ID]
	if !ok {
		c.State = domain.CourierIdle
		return
	}
	if now.Before(until) {
		return // this is the dwell time the cost model charges as handover
	}
	delete(r.handoverUntil, c.ID)
	r.finalizeDelivery(c, now)
}

// finalizeDelivery marks the current stop delivered and either advances the
// courier's tour to the next doorstep or, if this was the last (or only) stop,
// sends it home. now is when the handover actually completed, not when the
// courier arrived -- see driveToCustomer.
func (r *Runner) finalizeDelivery(c *domain.Courier, now time.Time) {
	a, o, ok := r.currentAssignment(c)
	if !ok {
		c.State = domain.CourierIdle
		return
	}

	o.DeliveredAt = now
	o.Status = domain.OrderDelivered
	r.delivered++

	// Late is derived here rather than left to the reader: a log line that
	// needs a second query to answer "did this miss the promise" is a log
	// line nobody checks.
	//
	// etaErrorSec below is near-zero BY CONSTRUCTION with the analytic
	// provider, and must not be read as evidence the model is accurate:
	// courier movement interpolates to arrive exactly when the provider
	// predicted, picking reserves exactly the duration that was scored, and
	// handover (above) waits exactly what was charged, so the only residue is
	// tick rounding (measured: -9s..+3s over 125 deliveries). It becomes a
	// real accuracy signal once travel time comes from a road network
	// independent of the estimate, or once anything re-plans mid-flight. The
	// field is emitted now so that comparison exists the moment either lands.
	slack := o.PromiseBy.Sub(now)
	r.World.log.Info("order delivered",
		obs.KeyEvent, obs.EventOrderDelivered,
		obs.KeyOrderID, o.ID,
		obs.KeyBranchID, o.BranchID,
		obs.KeyCourierID, c.ID,
		obs.SimTime(now),
		"totalSec", int(now.Sub(o.PlacedAt).Seconds()),
		"onTime", slack >= 0,
		"slackSec", int(slack.Seconds()),
		"projectedEta", a.ProjectedETA.Format("15:04:05"),
		"etaErrorSec", int(now.Sub(a.ProjectedETA).Seconds()),
	)

	// A tour keeps going: advance to the next doorstep instead of heading
	// home, and re-point AssignmentID at the new current stop so every
	// existing single-order code path keeps working.
	if t, ok := r.tourOf(c); ok {
		t.Advance()
		if next, more := t.CurrentOrderID(); more {
			c.AssignmentID = next
			c.State = domain.CourierToCustomer
			return
		}
		// Tour finished. Busy time is charged ONCE here, over the whole tour,
		// not per delivered order.
		//
		// Charging per order double-counted it: three orders on one tour each
		// added (now - AssignedAt), three overlapping intervals from the same
		// commit instant, which pushed courier utilisation past 100% and made
		// the fleet look busier the better bundling worked. The single-order
		// path below is the same formula with one stop, so nothing about the
		// already-published Greedy/Batched numbers moves.
		c.BusyTotal += now.Sub(t.CreatedAt)
		c.AssignmentID = ""
		c.TourID = ""
		c.State = domain.CourierReturning
		r.World.log.Info("tour completed",
			obs.KeyEvent, obs.EventTourCompleted,
			"tourId", t.ID,
			obs.KeyCourierID, c.ID,
			obs.SimTime(now),
			"stops", t.Len(),
			"tourSec", int(now.Sub(t.CreatedAt).Seconds()),
		)
		return
	}

	c.BusyTotal += now.Sub(o.AssignedAt)
	c.AssignmentID = ""
	c.State = domain.CourierReturning
}

// currentAssignment resolves the courier's current stop: the assignment and
// order for c.AssignmentID. Shared by driveToCustomer and finalizeDelivery so
// both always look up the SAME stop, whether or not a handover wait sits
// between arrival and finalizing it.
func (r *Runner) currentAssignment(c *domain.Courier) (*domain.Assignment, *domain.Order, bool) {
	a, ok := r.World.Assignment(c.AssignmentID)
	if !ok {
		return nil, nil, false
	}
	o, ok := r.World.Order(a.OrderID)
	if !ok {
		return nil, nil, false
	}
	return a, o, true
}

// tourOrderIDs is every order the courier is carrying: the whole tour manifest,
// or just fallback when it is running a plain single-order assignment. It lets
// one loop serve both paths instead of duplicating each state transition.
func (r *Runner) tourOrderIDs(c *domain.Courier, fallback string) []string {
	if t, ok := r.tourOf(c); ok {
		return t.OrderIDs
	}
	return []string{fallback}
}

// tourOf returns the courier's live tour, false when it is running a plain
// single-order assignment.
func (r *Runner) tourOf(c *domain.Courier) (*domain.Tour, bool) {
	if c.TourID == "" {
		return nil, false
	}
	return r.World.Tour(c.TourID)
}

func (r *Runner) driveHome(c *domain.Courier, now time.Time) {
	if !now.Before(c.ShiftEnd) {
		c.State = domain.CourierOffShift
		delete(r.legs, c.ID)
		return
	}
	b, ok := r.World.Branch(c.HomeBranchID)
	if !ok {
		c.State = domain.CourierIdle
		return
	}
	l := r.legFor(c, b.Loc, now)
	l.advance(c, now)
	if l.arrived(now) {
		delete(r.legs, c.ID)
		c.Loc = b.Loc
		c.State = domain.CourierIdle
	}
}

// legFor returns the courier's current leg, starting one if it has none or if
// its destination changed.
func (r *Runner) legFor(c *domain.Courier, dst domain.Point, now time.Time) *leg {
	if l, ok := r.legs[c.ID]; ok && l.to == dst {
		return l
	}
	l, err := startLeg(r.Routes, c, dst, now)
	if err != nil {
		// The analytic provider cannot fail; a network backend can. Treat it as a
		// zero-duration hop straight to the destination so the courier is not
		// stranded mid-run -- but log it, because a silent fallback here is
		// indistinguishable from the analytic backend having been selected all
		// along, which is exactly the confusion this event exists to catch.
		r.World.log.Warn("routing backend failed for this leg, falling back to a straight line",
			obs.KeyEvent, obs.EventRouteFallback,
			obs.KeyCourierID, c.ID,
			obs.KeyReason, err.Error(),
			obs.SimTime(now),
		)
		l = &leg{
			path:   domain.NewPolyline([]domain.Point{c.Loc, dst}),
			to:     dst,
			depart: now,
		}
	}
	r.legs[c.ID] = l
	return l
}

// expireStale abandons orders nobody could serve, so they stop being offered to
// the policy on every tick and are counted honestly as failures.
func (r *Runner) expireStale(now time.Time) {
	var branches []optimizer.BranchState
	for _, o := range r.World.PendingOrders() {
		if now.Sub(o.PromiseBy) <= DropAfter {
			continue
		}
		if branches == nil {
			branches = dispatchView{r.World}.Branches()
		}
		o.Status = domain.OrderDropped
		// Attribute the failure. An order no branch could ever fulfil is a
		// catalogue or coverage gap, not something the policy could have fixed.
		if ok, why := r.Engine.StructurallyServable(*o, branches, now); !ok {
			o.DropReason = "unservable: " + why
			r.unservable++
		} else {
			o.DropReason = "dispatch timeout: feasible somewhere, never reached in time"
			r.timedOut++
		}
		r.dropped++
		r.World.log.Warn("order dropped",
			obs.KeyEvent, obs.EventOrderDropped,
			obs.KeyOrderID, o.ID,
			obs.SimTime(now),
			obs.KeyReason, o.DropReason,
			"waitedSec", int(now.Sub(o.PlacedAt).Seconds()),
			"pastPromiseSec", int(now.Sub(o.PromiseBy).Seconds()),
		)
	}
}

// dispatchView adapts World to the optimizer's Dispatcher interface. It exists
// so the optimizer package never imports the simulator.
type dispatchView struct{ w *World }

func (d dispatchView) Branches() []optimizer.BranchState {
	bs := d.w.Branches()
	out := make([]optimizer.BranchState, 0, len(bs))
	for _, b := range bs {
		out = append(out, optimizer.BranchState{Branch: b, Queue: d.w.Queue(b.ID)})
	}
	return out
}

func (d dispatchView) AvailableCouriers(now time.Time) []*domain.Courier {
	return d.w.AvailableCouriers(now)
}

func (d dispatchView) Commit(a domain.Assignment, pickDur time.Duration, now time.Time) error {
	return d.w.Commit(a, pickDur, now)
}

func (d dispatchView) CommitTour(t *domain.Tour, as []domain.Assignment, pickDur time.Duration, now time.Time) error {
	return d.w.CommitTour(t, as, pickDur, now)
}

func (d dispatchView) RecordDecision(dec domain.Decision) { d.w.RecordDecision(dec) }
