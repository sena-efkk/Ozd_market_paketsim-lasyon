package sim

import (
	"testing"

	"marketpaket/internal/domain"
)

// advanceUntil ticks the scenario until pred is true, or fails the test if it
// never becomes true within maxTicks. Every test below needs the simulation to
// reach a specific courier state before it can act, and a bounded loop is what
// keeps a broken precondition a fast, clear failure instead of a hang.
func advanceUntil(t *testing.T, sc *Scenario, maxTicks int, pred func() bool) {
	t.Helper()
	for i := 0; i < maxTicks; i++ {
		if pred() {
			return
		}
		sc.Runner.Tick()
	}
	t.Fatalf("condition not met after %d ticks", maxTicks)
}

func firstCourierInState(sc *Scenario, want domain.CourierState) (*domain.Courier, bool) {
	for _, c := range sc.World.Couriers() {
		if c.State == want {
			return c, true
		}
	}
	return nil, false
}

// TestCompleteCurrentStopFinalizesEarly is the courier panel's core promise: a
// real "Teslim Ettim" confirmation completes the delivery AT THE MOMENT it is
// clicked, not whenever the virtual clock or the modelled handover timer would
// otherwise have gotten there.
func TestCompleteCurrentStopFinalizesEarly(t *testing.T) {
	cfg := testConfig()
	sc, err := NewScenario(cfg)
	if err != nil {
		t.Fatal(err)
	}

	var target *domain.Courier
	advanceUntil(t, sc, 20000, func() bool {
		c, ok := firstCourierInState(sc, domain.CourierToCustomer)
		if ok {
			target = c
		}
		return ok
	})
	orderID := target.AssignmentID
	if orderID == "" {
		t.Fatal("courier is to_customer with no AssignmentID")
	}

	now := sc.Clock.Now()
	if err := sc.Runner.CompleteCurrentStop(target.ID, now); err != nil {
		t.Fatalf("CompleteCurrentStop: %v", err)
	}

	o, ok := sc.World.Order(orderID)
	if !ok {
		t.Fatalf("order %s vanished", orderID)
	}
	if o.Status != domain.OrderDelivered {
		t.Fatalf("order status = %v, want delivered", o.Status)
	}
	if !o.DeliveredAt.Equal(now) {
		t.Fatalf("DeliveredAt = %v, want %v -- the confirmation instant, not a later simulated arrival",
			o.DeliveredAt, now)
	}
}

// A confirmation must not be accepted from a courier who isn't actually
// carrying anything to a customer -- otherwise the button could fabricate a
// delivery for whatever the courier happens to be doing.
func TestCompleteCurrentStopRejectsWrongState(t *testing.T) {
	cfg := testConfig()
	sc, err := NewScenario(cfg)
	if err != nil {
		t.Fatal(err)
	}

	c, ok := firstCourierInState(sc, domain.CourierIdle)
	if !ok {
		t.Fatal("expected an idle courier at tick 0, found none")
	}
	if err := sc.Runner.CompleteCurrentStop(c.ID, sc.Clock.Now()); err == nil {
		t.Fatal("CompleteCurrentStop on an idle courier should be rejected, not silently succeed")
	}
}

func TestCompleteCurrentStopUnknownCourier(t *testing.T) {
	cfg := testConfig()
	sc, err := NewScenario(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Runner.CompleteCurrentStop("CR-NOPE", sc.Clock.Now()); err == nil {
		t.Fatal("expected an error for an unknown courier id")
	}
}

// A courier cannot confirm pickup before the basket is actually packed --
// tapping the button early must be rejected, not silently accepted.
func TestConfirmPickupRejectsBeforePickingIsDone(t *testing.T) {
	cfg := testConfig()
	sc, err := NewScenario(cfg)
	if err != nil {
		t.Fatal(err)
	}

	var target *domain.Courier
	advanceUntil(t, sc, 20000, func() bool {
		c, ok := firstCourierInState(sc, domain.CourierAtBranch)
		if ok {
			target = c
		}
		return ok
	})

	a, ok := sc.World.Assignment(target.AssignmentID)
	if !ok {
		t.Fatal("courier at branch has no assignment")
	}
	now := sc.Clock.Now()
	if !now.Before(a.PickingDoneAt) {
		t.Skip("picking already finished the instant the courier arrived; nothing to test here")
	}

	if err := sc.Runner.ConfirmPickup(target.ID, now); err == nil {
		t.Fatal("ConfirmPickup succeeded before picking was done")
	}
	if target.State != domain.CourierAtBranch {
		t.Fatalf("courier state = %v after a rejected confirm, want unchanged at_branch", target.State)
	}
}

// Once picking genuinely finishes, confirming departs the branch immediately
// -- the same transition waitForPicking would eventually make automatically,
// just not waiting for the next tick to notice. Advancing to the exact tick
// before that automatic transition would fire is what makes this test
// exercise ConfirmPickup's own code path rather than racing the automatic one.
func TestConfirmPickupSucceedsOncePickingIsDone(t *testing.T) {
	cfg := testConfig()
	sc, err := NewScenario(cfg)
	if err != nil {
		t.Fatal(err)
	}

	var target *domain.Courier
	var assignment *domain.Assignment
	advanceUntil(t, sc, 20000, func() bool {
		c, ok := firstCourierInState(sc, domain.CourierAtBranch)
		if !ok {
			return false
		}
		a, ok := sc.World.Assignment(c.AssignmentID)
		if !ok {
			return false
		}
		target, assignment = c, a
		return true
	})

	for sc.Clock.Now().Before(assignment.PickingDoneAt) {
		sc.Runner.Tick()
	}
	if target.State != domain.CourierAtBranch {
		t.Fatalf("courier already left the branch automatically before ConfirmPickup could be exercised; state = %v", target.State)
	}

	orderID := target.AssignmentID
	now := sc.Clock.Now()
	if err := sc.Runner.ConfirmPickup(target.ID, now); err != nil {
		t.Fatalf("ConfirmPickup: %v", err)
	}
	if target.State != domain.CourierToCustomer {
		t.Fatalf("courier state = %v, want to_customer", target.State)
	}
	o, ok := sc.World.Order(orderID)
	if !ok {
		t.Fatalf("order %s vanished", orderID)
	}
	if o.Status != domain.OrderInTransit {
		t.Fatalf("order status = %v, want in_transit", o.Status)
	}
	if o.PickedUpAt.IsZero() {
		t.Fatal("PickedUpAt was not set")
	}
}

func TestConfirmPickupRejectsWrongState(t *testing.T) {
	cfg := testConfig()
	sc, err := NewScenario(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c, ok := firstCourierInState(sc, domain.CourierIdle)
	if !ok {
		t.Fatal("expected an idle courier at tick 0, found none")
	}
	if err := sc.Runner.ConfirmPickup(c.ID, sc.Clock.Now()); err == nil {
		t.Fatal("ConfirmPickup on an idle courier should be rejected, not silently succeed")
	}
}

// On a multi-drop tour, confirming the current stop must advance to the NEXT
// stop -- not send the courier home -- exactly like a real arrival would.
func TestCompleteCurrentStopAdvancesATour(t *testing.T) {
	cfg := testConfig()
	cfg.Policy = "bundled"
	sc, err := NewScenario(cfg)
	if err != nil {
		t.Fatal(err)
	}

	var target *domain.Courier
	advanceUntil(t, sc, 20000, func() bool {
		for _, c := range sc.World.Couriers() {
			if c.State != domain.CourierToCustomer || c.TourID == "" {
				continue
			}
			if tr, ok := sc.World.Tour(c.TourID); ok && tr.Len() > 1 {
				target = c
				return true
			}
		}
		return false
	})

	tr, _ := sc.World.Tour(target.TourID)
	firstStop := target.AssignmentID
	nextStop, more := tr.OrderIDs[tr.Stop+1], tr.Stop+1 < tr.Len()
	if !more {
		t.Fatal("test picked the tour's last stop; want an earlier one to verify advancement")
	}

	if err := sc.Runner.CompleteCurrentStop(target.ID, sc.Clock.Now()); err != nil {
		t.Fatalf("CompleteCurrentStop: %v", err)
	}

	if o, ok := sc.World.Order(firstStop); !ok || o.Status != domain.OrderDelivered {
		t.Fatalf("first stop %s was not marked delivered", firstStop)
	}
	if target.State != domain.CourierToCustomer {
		t.Fatalf("courier state = %v after an earlier stop, want to_customer (heading to the next one)", target.State)
	}
	if target.AssignmentID != nextStop {
		t.Fatalf("AssignmentID = %s, want %s (the tour's next stop)", target.AssignmentID, nextStop)
	}
	if target.TourID == "" {
		t.Fatal("courier lost its TourID after completing one stop of a multi-stop tour")
	}
}

func TestStartBreakOnlyFromIdle(t *testing.T) {
	cfg := testConfig()
	sc, err := NewScenario(cfg)
	if err != nil {
		t.Fatal(err)
	}

	c, ok := firstCourierInState(sc, domain.CourierIdle)
	if !ok {
		t.Fatal("expected an idle courier at tick 0")
	}
	if err := sc.Runner.StartBreak(c.ID, sc.Clock.Now()); err != nil {
		t.Fatalf("StartBreak from idle: %v", err)
	}
	if c.State != domain.CourierOnBreak {
		t.Fatalf("state = %v, want on_break", c.State)
	}

	// A second courier mid-tour must not be able to walk off a delivery.
	var busy *domain.Courier
	advanceUntil(t, sc, 20000, func() bool {
		bc, ok := firstCourierInState(sc, domain.CourierToCustomer)
		if ok {
			busy = bc
		}
		return ok
	})
	if err := sc.Runner.StartBreak(busy.ID, sc.Clock.Now()); err == nil {
		t.Fatal("StartBreak succeeded on a courier mid-delivery, should be rejected")
	}
}

func TestOnBreakCourierIsNotDispatched(t *testing.T) {
	cfg := testConfig()
	sc, err := NewScenario(cfg)
	if err != nil {
		t.Fatal(err)
	}

	now := sc.Clock.Now()
	for _, c := range sc.World.Couriers() {
		if err := sc.Runner.StartBreak(c.ID, now); err != nil {
			t.Fatalf("StartBreak(%s): %v", c.ID, err)
		}
	}

	avail := sc.World.AvailableCouriers(now)
	if len(avail) != 0 {
		t.Fatalf("AvailableCouriers() = %d couriers, want 0: an on_break courier must not be dispatchable", len(avail))
	}
}

func TestEndBreakReturnsToIdleAndDispatchable(t *testing.T) {
	cfg := testConfig()
	sc, err := NewScenario(cfg)
	if err != nil {
		t.Fatal(err)
	}

	c, ok := firstCourierInState(sc, domain.CourierIdle)
	if !ok {
		t.Fatal("expected an idle courier at tick 0")
	}
	now := sc.Clock.Now()
	if err := sc.Runner.StartBreak(c.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := sc.Runner.EndBreak(c.ID, now); err != nil {
		t.Fatalf("EndBreak: %v", err)
	}
	if c.State != domain.CourierIdle {
		t.Fatalf("state = %v, want idle", c.State)
	}

	found := false
	for _, avail := range sc.World.AvailableCouriers(now) {
		if avail.ID == c.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("courier is idle after EndBreak but AvailableCouriers does not list it")
	}
}

func TestEndBreakRejectsWrongState(t *testing.T) {
	cfg := testConfig()
	sc, err := NewScenario(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c, ok := firstCourierInState(sc, domain.CourierIdle)
	if !ok {
		t.Fatal("expected an idle courier at tick 0")
	}
	if err := sc.Runner.EndBreak(c.ID, sc.Clock.Now()); err == nil {
		t.Fatal("EndBreak on a courier that never started a break should be rejected")
	}
}
