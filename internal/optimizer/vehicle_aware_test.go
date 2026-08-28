package optimizer

import (
	"testing"
	"time"

	"marketpaket/internal/domain"
)

// A small basket must be dispatched the instant a courier is free -- unlike
// Batched/Bundled, VehicleAware's immediate half has no window to wait out.
func TestVehicleAwareDispatchesSmallOrdersImmediately(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	bs := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	eng := tourEngine(t, DefaultTourLimits())

	small := order("SMALL", eastOf(bs.Branch.Loc, 1), now, 120*time.Minute, domain.CatAmbient)
	pending := []*domain.Order{&small}
	couriers := couriersAt(t, bs.Branch.Loc, 1, now.Add(8*time.Hour))
	d := newFakeDispatch([]BranchState{bs}, couriers)

	v := NewVehicleAware()
	v.SplitUnits = 100 // small's basket (1 unit) qualifies

	assigned := v.Tick(eng, d, pending, now)
	if assigned != 1 {
		t.Fatalf("small order was not dispatched on the very first tick, got %d assigned", assigned)
	}
}

// A basket over SplitUnits must behave exactly like plain Batched: nothing on
// the first tick, solved once the window elapses.
func TestVehicleAwareWaitsForWindowOnLargeOrders(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	bs := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	eng := tourEngine(t, DefaultTourLimits())

	large := order("LARGE", eastOf(bs.Branch.Loc, 1), now, 120*time.Minute, domain.CatAmbient)
	large.Lines = []domain.OrderLine{{SKU: "SKU-1", Qty: 50, Category: domain.CatAmbient}}
	pending := []*domain.Order{&large}
	couriers := couriersAt(t, bs.Branch.Loc, 1, now.Add(8*time.Hour))
	d := newFakeDispatch([]BranchState{bs}, couriers)

	v := NewVehicleAware()
	v.SplitUnits = 10 // 50 units exceeds this -- must go through Windowed

	if assigned := v.Tick(eng, d, pending, now); assigned != 0 {
		t.Fatalf("large order should wait for the window like plain Batched, got %d assigned on first tick", assigned)
	}
	if assigned := v.Tick(eng, d, pending, now.Add(v.Windowed.Window)); assigned != 1 {
		t.Fatalf("large order should be assigned once the window elapses, got %d", assigned)
	}
}

// The stranding guarantee: a small-classified order that Immediate cannot
// place right now (no courier free at that instant) must still reach
// Windowed instead of silently waiting on a pipeline that will never revisit
// it -- see VehicleAware.Tick's doc.
func TestVehicleAwareNeverStrandsAnOrder(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	bs := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	eng := tourEngine(t, DefaultTourLimits())

	small := order("SMALL", eastOf(bs.Branch.Loc, 1), now, 120*time.Minute, domain.CatAmbient)
	pending := []*domain.Order{&small}
	couriers := couriersAt(t, bs.Branch.Loc, 1, now.Add(8*time.Hour))
	d := newFakeDispatch([]BranchState{bs}, couriers)
	d.busyCouriers[couriers[0].ID] = true // nobody free for the immediate pass

	v := NewVehicleAware()
	v.SplitUnits = 100

	// First tick: Immediate can find no free courier, so it assigns nothing.
	// Windowed also just starts its own window on this call (matching plain
	// Batched's own first-tick behaviour) -- the order must not be lost.
	if assigned := v.Tick(eng, d, pending, now); assigned != 0 {
		t.Fatalf("nothing should be assignable yet, got %d", assigned)
	}
	if small.Status != domain.OrderPending {
		t.Fatalf("order status = %v, want still pending after a tick with no free courier", small.Status)
	}

	// The courier frees up (as it would once whatever it was doing elsewhere
	// finishes), and the window elapses.
	d.busyCouriers[couriers[0].ID] = false
	if assigned := v.Tick(eng, d, pending, now.Add(v.Windowed.Window)); assigned != 1 {
		t.Fatalf("order was stranded: expected Windowed to pick it up once the window elapsed and a courier was free, got %d assigned", assigned)
	}
}
