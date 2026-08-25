package sim

import (
	"fmt"
	"log/slog"
	"sync"
	"time"

	"marketpaket/internal/branchops"
	"marketpaket/internal/domain"
	"marketpaket/internal/obs"
	"marketpaket/internal/store"
)

// World holds all mutable operational state.
//
// DETERMINISM RULE: every accessor that returns a collection returns it in a
// fixed order, backed by an explicit slice. Go randomises map iteration on
// purpose, so an optimizer looping over a map would produce a different answer
// on every run even with a fixed seed -- and the failure is intermittent, which
// makes it far worse than a crash. Nothing outside this file may iterate the
// maps directly.
//
// CONCURRENCY RULE: the simulation loop is the only writer. Readers (HTTP
// handlers, the WebSocket broadcaster) go through Snapshot, which copies under
// the read lock.
type World struct {
	mu sync.RWMutex

	// log receives lifecycle events. Never nil -- NewWorld installs a discarding
	// logger so no call site has to nil-check.
	log *slog.Logger

	branches    map[string]domain.Branch
	branchIDs   []string // fixed order
	queues      map[string]*branchops.Queue
	couriers    map[string]*domain.Courier
	courierIDs  []string // fixed order
	orders      map[string]*domain.Order
	orderIDs    []string // insertion order
	assignments map[string]*domain.Assignment
	tours       map[string]*domain.Tour
	decisions   map[string]*domain.Decision
	decisionIDs []string

	// gpsMu guards gpsHistory independently of mu -- see AddGPS's doc for why
	// real-device GPS ingestion deliberately does not share the sim loop's lock.
	gpsMu      sync.RWMutex
	gpsHistory map[string][]GPSPoint
}

// NewWorld builds a world from the seed with no couriers or orders yet.
func NewWorld(s *store.Seed) *World {
	w := &World{
		log:         obs.Discard(),
		branches:    make(map[string]domain.Branch, len(s.Branches)),
		queues:      make(map[string]*branchops.Queue, len(s.Branches)),
		couriers:    make(map[string]*domain.Courier),
		orders:      make(map[string]*domain.Order),
		assignments: make(map[string]*domain.Assignment),
		tours:       make(map[string]*domain.Tour),
		decisions:   make(map[string]*domain.Decision),
	}
	for _, b := range s.Branches {
		w.branches[b.ID] = b
		w.branchIDs = append(w.branchIDs, b.ID)
		w.queues[b.ID] = branchops.NewQueue(b.Pickers)
	}
	return w
}

// SetLogger installs the lifecycle logger. Measurement runs leave the default
// discarding logger in place so logging cannot alter or slow a result.
func (w *World) SetLogger(l *slog.Logger) {
	if l != nil {
		w.log = l
	}
}

// --- branches -------------------------------------------------------------

// Branches returns every branch in seed order.
func (w *World) Branches() []domain.Branch {
	w.mu.RLock()
	defer w.mu.RUnlock()
	out := make([]domain.Branch, 0, len(w.branchIDs))
	for _, id := range w.branchIDs {
		out = append(out, w.branches[id])
	}
	return out
}

func (w *World) Branch(id string) (domain.Branch, bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	b, ok := w.branches[id]
	return b, ok
}

// Queue returns the picker queue for a branch. The caller must hold no lock;
// Queue itself is only touched by the simulation loop and the optimizer, which
// run in the same goroutine.
func (w *World) Queue(branchID string) *branchops.Queue {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.queues[branchID]
}

// --- couriers -------------------------------------------------------------

// AddCourier registers a courier. Panics on a duplicate id: a silently dropped
// courier would quietly change every metric.
func (w *World) AddCourier(c domain.Courier) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, exists := w.couriers[c.ID]; exists {
		panic(fmt.Sprintf("sim: duplicate courier id %q", c.ID))
	}
	cp := c
	w.couriers[c.ID] = &cp
	w.courierIDs = append(w.courierIDs, c.ID)
}

// Couriers returns every courier in registration order.
func (w *World) Couriers() []*domain.Courier {
	w.mu.RLock()
	defer w.mu.RUnlock()
	out := make([]*domain.Courier, 0, len(w.courierIDs))
	for _, id := range w.courierIDs {
		out = append(out, w.couriers[id])
	}
	return out
}

// AvailableCouriers returns couriers that can take work at now, in fixed order.
func (w *World) AvailableCouriers(now time.Time) []*domain.Courier {
	w.mu.RLock()
	defer w.mu.RUnlock()
	var out []*domain.Courier
	for _, id := range w.courierIDs {
		c := w.couriers[id]
		if c.State.Available() && now.Before(c.ShiftEnd) {
			out = append(out, c)
		}
	}
	return out
}

func (w *World) Courier(id string) (*domain.Courier, bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	c, ok := w.couriers[id]
	return c, ok
}

// --- orders ---------------------------------------------------------------

// AddOrder registers a new order and returns the stored pointer.
func (w *World) AddOrder(o domain.Order) *domain.Order {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, exists := w.orders[o.ID]; exists {
		panic(fmt.Sprintf("sim: duplicate order id %q", o.ID))
	}
	cp := o
	w.orders[o.ID] = &cp
	w.orderIDs = append(w.orderIDs, o.ID)

	w.log.Info("order placed",
		obs.KeyEvent, obs.EventOrderPlaced,
		obs.KeyOrderID, o.ID,
		obs.SimTime(o.PlacedAt),
		"lines", len(o.Lines),
		"units", o.ItemCount(),
		"coldTier", o.ColdTier().String(),
		"promiseBy", o.PromiseBy.Format("15:04:05"),
		"destLat", o.Dest.Lat, "destLng", o.Dest.Lng,
	)
	return &cp
}

// Orders returns every order in arrival order.
func (w *World) Orders() []*domain.Order {
	w.mu.RLock()
	defer w.mu.RUnlock()
	out := make([]*domain.Order, 0, len(w.orderIDs))
	for _, id := range w.orderIDs {
		out = append(out, w.orders[id])
	}
	return out
}

// PendingOrders returns unassigned orders in arrival order, which is the order
// a first-come-first-served policy must respect.
func (w *World) PendingOrders() []*domain.Order {
	w.mu.RLock()
	defer w.mu.RUnlock()
	var out []*domain.Order
	for _, id := range w.orderIDs {
		if o := w.orders[id]; o.Status == domain.OrderPending {
			out = append(out, o)
		}
	}
	return out
}

func (w *World) Order(id string) (*domain.Order, bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	o, ok := w.orders[id]
	return o, ok
}

// --- assignments and decisions --------------------------------------------

// Commit binds an order to a branch and courier and reserves picking capacity.
// It is the single place where an assignment becomes real, so the order,
// courier and branch queue can never drift out of agreement.
func (w *World) Commit(a domain.Assignment, pickDur time.Duration, now time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	o, ok := w.orders[a.OrderID]
	if !ok {
		return fmt.Errorf("commit: unknown order %q", a.OrderID)
	}
	if o.Status != domain.OrderPending {
		return fmt.Errorf("commit: order %s is %s, not pending", o.ID, o.Status)
	}
	c, ok := w.couriers[a.CourierID]
	if !ok {
		return fmt.Errorf("commit: unknown courier %q", a.CourierID)
	}
	if !c.State.Available() {
		return fmt.Errorf("commit: courier %s is %s", c.ID, c.State)
	}
	q, ok := w.queues[a.BranchID]
	if !ok {
		return fmt.Errorf("commit: unknown branch %q", a.BranchID)
	}

	a.PickingDoneAt = q.Reserve(now, pickDur)
	a.PickDuration = pickDur

	o.Status = domain.OrderAssigned
	o.AssignedAt = now
	o.BranchID = a.BranchID
	o.CourierID = a.CourierID

	c.State = domain.CourierToBranch
	c.AssignmentID = a.OrderID

	cp := a
	w.assignments[a.OrderID] = &cp

	w.log.Info("order assigned",
		obs.KeyEvent, obs.EventOrderAssigned,
		obs.KeyOrderID, a.OrderID,
		obs.KeyBranchID, a.BranchID,
		obs.KeyCourierID, a.CourierID,
		obs.KeyPolicy, a.Policy,
		obs.SimTime(now),
		// Projected values, so a later delivered event can be compared against
		// what the model promised at assignment time.
		"projectedEta", a.ProjectedETA.Format("15:04:05"),
		"pickDurationSec", int(pickDur.Seconds()),
		"queueWaitSec", int(a.PickingDoneAt.Sub(now).Seconds()-pickDur.Seconds()),
		"waitedSinceOrderSec", int(now.Sub(o.PlacedAt).Seconds()),
	)
	return nil
}

// CommitTour binds a whole multi-drop tour: every order in it, one courier, and
// ONE picking reservation for the merged basket.
//
// The single reservation is the point. A tour is one trip to one branch, so the
// picker walks the floor once; reserving k times would charge the branch k
// queue slots for one pick and make bundling look like it congests the store it
// actually relieves. Every assignment in the tour therefore shares the same
// PickingDoneAt, which is also what keeps the queue-wait figure in metrics.Build
// correct without special-casing tours.
//
// It is all-or-nothing. The whole tour is validated before anything is mutated,
// because a half-committed tour would leave orders assigned to a courier that
// never received the rest of them -- undeliverable, and invisible to every
// consistency check in the system.
func (w *World) CommitTour(t *domain.Tour, as []domain.Assignment, pickDur time.Duration, now time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if t == nil || t.Len() == 0 {
		return fmt.Errorf("commitTour: empty tour")
	}
	if len(as) != t.Len() {
		return fmt.Errorf("commitTour: tour %s has %d stops but %d assignments", t.ID, t.Len(), len(as))
	}
	if _, exists := w.tours[t.ID]; exists {
		return fmt.Errorf("commitTour: duplicate tour id %q", t.ID)
	}

	c, ok := w.couriers[t.CourierID]
	if !ok {
		return fmt.Errorf("commitTour: unknown courier %q", t.CourierID)
	}
	if !c.State.Available() {
		return fmt.Errorf("commitTour: courier %s is %s", c.ID, c.State)
	}
	q, ok := w.queues[t.BranchID]
	if !ok {
		return fmt.Errorf("commitTour: unknown branch %q", t.BranchID)
	}

	// --- validate everything before mutating anything ------------------------
	orders := make([]*domain.Order, 0, len(as))
	for i, a := range as {
		if a.OrderID != t.OrderIDs[i] {
			return fmt.Errorf("commitTour: assignment %d is for %s, tour stop %d is %s",
				i, a.OrderID, i, t.OrderIDs[i])
		}
		if a.CourierID != t.CourierID {
			return fmt.Errorf("commitTour: assignment for %s names courier %s, tour is %s",
				a.OrderID, a.CourierID, t.CourierID)
		}
		if a.BranchID != t.BranchID {
			return fmt.Errorf("commitTour: assignment for %s names branch %s, tour is %s",
				a.OrderID, a.BranchID, t.BranchID)
		}
		o, ok := w.orders[a.OrderID]
		if !ok {
			return fmt.Errorf("commitTour: unknown order %q", a.OrderID)
		}
		if o.Status != domain.OrderPending {
			return fmt.Errorf("commitTour: order %s is %s, not pending", o.ID, o.Status)
		}
		orders = append(orders, o)
	}

	// --- commit --------------------------------------------------------------
	pickingDoneAt := q.Reserve(now, pickDur)

	for i, a := range as {
		a.TourID = t.ID
		a.StopIndex = i
		a.PickingDoneAt = pickingDoneAt
		a.PickDuration = pickDur

		o := orders[i]
		o.Status = domain.OrderAssigned
		o.AssignedAt = now
		o.BranchID = a.BranchID
		o.CourierID = a.CourierID

		cp := a
		w.assignments[a.OrderID] = &cp
	}

	cp := *t
	w.tours[t.ID] = &cp

	c.State = domain.CourierToBranch
	c.TourID = t.ID
	// The courier heads for the first stop. AssignmentID stays "the order at the
	// current stop", which is what lets the existing single-order leg handling,
	// dashboard readout and assignment lookup work unchanged on a tour.
	c.AssignmentID = t.OrderIDs[0]

	w.log.Info("tour assigned",
		obs.KeyEvent, obs.EventTourAssigned,
		"tourId", t.ID,
		obs.KeyBranchID, t.BranchID,
		obs.KeyCourierID, t.CourierID,
		obs.KeyPolicy, as[0].Policy,
		obs.SimTime(now),
		"stops", t.Len(),
		"orderIds", t.OrderIDs,
		"pickDurationSec", int(pickDur.Seconds()),
		"queueWaitSec", int(pickingDoneAt.Sub(now).Seconds()-pickDur.Seconds()),
		"projectedEta", as[len(as)-1].ProjectedETA.Format("15:04:05"),
	)
	return nil
}

// Tour returns a committed tour by id.
func (w *World) Tour(id string) (*domain.Tour, bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	t, ok := w.tours[id]
	return t, ok
}

func (w *World) Assignment(orderID string) (*domain.Assignment, bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	a, ok := w.assignments[orderID]
	return a, ok
}

// RecordDecision stores the audit record for an order's dispatch choice.
func (w *World) RecordDecision(d domain.Decision) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, exists := w.decisions[d.OrderID]; !exists {
		w.decisionIDs = append(w.decisionIDs, d.OrderID)
	}
	cp := d
	w.decisions[d.OrderID] = &cp
}

func (w *World) Decision(orderID string) (*domain.Decision, bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	d, ok := w.decisions[orderID]
	return d, ok
}

// RecentDecisions returns up to n most recent decisions, newest first.
func (w *World) RecentDecisions(n int) []*domain.Decision {
	w.mu.RLock()
	defer w.mu.RUnlock()
	out := make([]*domain.Decision, 0, n)
	for i := len(w.decisionIDs) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, w.decisions[w.decisionIDs[i]])
	}
	return out
}
