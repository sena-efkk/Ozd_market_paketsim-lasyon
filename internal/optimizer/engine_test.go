package optimizer

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"marketpaket/internal/branchops"
	"marketpaket/internal/domain"
	"marketpaket/internal/routing"
)

// --- fixtures -------------------------------------------------------------

// fakeStock carries everything unless a SKU is explicitly withheld.
type fakeStock struct{ withheld map[string]map[string]bool }

func newFakeStock() fakeStock { return fakeStock{withheld: map[string]map[string]bool{}} }

func (f fakeStock) Missing(branchID string, skus []string) []string {
	var out []string
	for _, s := range skus {
		if f.withheld[branchID][s] {
			out = append(out, s)
		}
	}
	return out
}

func (f fakeStock) Name(sku string) string   { return sku }
func (f fakeStock) Price(sku string) float64 { return 0 }

func (f fakeStock) withhold(branchID, sku string) {
	if f.withheld[branchID] == nil {
		f.withheld[branchID] = map[string]bool{}
	}
	f.withheld[branchID][sku] = true
}

var (
	customer = domain.Point{Lat: 40.2000, Lng: 29.0000}
	nearLoc  = domain.Point{Lat: 40.2000, Lng: 29.0100} // ~850m from customer
	farLoc   = domain.Point{Lat: 40.2100, Lng: 28.9700} // ~2.8km from customer
)

func testEngine() *Engine { return New(routing.NewAnalytic(), newFakeStock()) }

// branchPair returns a nearby branch and a distant one, with independently
// configurable picker counts.
func branchPair(nearPickers, farPickers int) (near, far BranchState) {
	near = BranchState{
		Branch: domain.Branch{ID: "NEAR", Name: "Near", Loc: nearLoc,
			ServiceRadiusM: 6000, Pickers: nearPickers, BasePrepTime: 3 * time.Minute,
			OpenFrom: 8 * time.Hour, OpenTo: 22 * time.Hour},
		Queue: branchops.NewQueue(nearPickers),
	}
	far = BranchState{
		Branch: domain.Branch{ID: "FAR", Name: "Far", Loc: farLoc,
			ServiceRadiusM: 6000, Pickers: farPickers, BasePrepTime: 3 * time.Minute,
			OpenFrom: 8 * time.Hour, OpenTo: 22 * time.Hour},
		Queue: branchops.NewQueue(farPickers),
	}
	return
}

func testOrder(now time.Time) domain.Order {
	lines := make([]domain.OrderLine, 0, 12)
	for i := 0; i < 12; i++ {
		q := 1
		if i < 8 {
			q = 2
		}
		lines = append(lines, domain.OrderLine{
			SKU:      fmt.Sprintf("S%02d", i),
			Qty:      q,
			Category: domain.CatAmbient,
		})
	}
	return domain.Order{
		ID: "ORD-1", Dest: customer, Lines: lines,
		Status: domain.OrderPending, PlacedAt: now, PromiseBy: now.Add(45 * time.Minute),
	}
}

func testCourier(id string, loc domain.Point, now time.Time) *domain.Courier {
	return &domain.Courier{
		ID: id, Loc: loc, State: domain.CourierIdle,
		ShiftEnd: now.Add(8 * time.Hour), SpeedKmh: 30,
	}
}

func noon() time.Time { return time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR) }

// --- the central claim ----------------------------------------------------

// TestIdleBranchBeatsCongestedNearerBranch is the project's main claim. Both
// halves matter: with empty queues proximity must win, and only congestion may
// flip it. Asserting one half alone would prove nothing about the queue model.
func TestIdleBranchBeatsCongestedNearerBranch(t *testing.T) {
	e := testEngine()
	now := noon()
	o := testOrder(now)
	c := testCourier("CR-1", domain.Point{Lat: 40.2050, Lng: 28.9900}, now)

	t.Run("idle queues: nearer branch wins", func(t *testing.T) {
		near, far := branchPair(1, 4)
		cands := e.Candidates(o, []BranchState{near, far}, []*domain.Courier{c}, now)
		for _, x := range cands {
			t.Logf("  %s", x)
		}
		if cands[0].BranchID != "NEAR" {
			t.Fatalf("with idle queues the nearer branch must win, got %s", cands[0].BranchID)
		}
	})

	t.Run("congested near branch: distant idle branch wins", func(t *testing.T) {
		near, far := branchPair(1, 4)
		// Three 15-minute baskets on a single picker: a new basket queues ~45min.
		for i := 0; i < 3; i++ {
			near.Queue.Reserve(now, 15*time.Minute)
		}
		t.Logf("NEAR queue wait now %v (depth %d)", near.Queue.Wait(now), near.Queue.Depth(now))

		cands := e.Candidates(o, []BranchState{near, far}, []*domain.Courier{c}, now)
		for _, x := range cands {
			t.Logf("  %s", x)
		}
		if cands[0].BranchID != "FAR" {
			t.Fatalf("congestion must override proximity, got %s", cands[0].BranchID)
		}

		dec := Explain(o, cands, "test", now, 5)
		t.Logf("explanation: %s", dec.Summary)
		if !strings.Contains(dec.Summary, "Far") {
			t.Error("explanation should name the chosen branch")
		}
		if !strings.Contains(dec.Summary, "Runner-up") {
			t.Error("explanation should compare against the rejected branch")
		}
	})
}

// --- ETA construction -----------------------------------------------------

// TestPickingAndRideOverlap guards the modelling error that inflates every ETA:
// picking and the ride to the branch run concurrently, so pickup is at the later
// of the two and never their sum.
func TestPickingAndRideOverlap(t *testing.T) {
	e := testEngine()
	now := noon()
	o := testOrder(now)
	near, _ := branchPair(4, 4)

	// A courier parked at the branch has a ~0 ride, so the ETA is picking plus
	// the customer leg -- the ride must contribute nothing on top.
	cb := e.Score(o, near, testCourier("CR-AT", nearLoc, now), now)
	if !cb.Feasible() {
		t.Fatalf("unexpected rejection: %v", cb.Violations)
	}
	want := cb.Picking + cb.ToCustomer
	got := cb.ETA.Sub(now)
	t.Logf("picking=%v toBranch=%v toCustomer=%v -> eta in %v",
		cb.Picking.Round(time.Second), cb.ToBranch.Round(time.Second),
		cb.ToCustomer.Round(time.Second), got.Round(time.Second))

	if diff := got - want; diff > time.Second || diff < -time.Second {
		t.Errorf("ETA %v should equal picking+customer leg %v when the courier is already there", got, want)
	}
}

// TestDistantCourierDoesNotAddToPickingTime is the other half of the overlap
// property: a courier far enough away governs pickup on its own, and the ETA
// must be the ride plus the customer leg, not ride+picking+customer.
func TestDistantCourierDoesNotAddToPickingTime(t *testing.T) {
	e := testEngine()
	now := noon()
	o := testOrder(now)
	near, _ := branchPair(4, 4)

	// Far enough that the ride exceeds the ~11 minute pick.
	distant := testCourier("CR-FAR", domain.Point{Lat: 40.2600, Lng: 29.1200}, now)
	cb := e.Score(o, near, distant, now)
	if !cb.Feasible() {
		t.Fatalf("unexpected rejection: %v", cb.Violations)
	}
	if cb.ToBranch <= cb.Picking {
		t.Skipf("courier ride %v did not exceed picking %v; fixture needs a farther courier",
			cb.ToBranch, cb.Picking)
	}
	want := cb.ToBranch + cb.ToCustomer
	got := cb.ETA.Sub(now)
	t.Logf("ride %v governs over picking %v -> eta in %v (picking absorbed)",
		cb.ToBranch.Round(time.Second), cb.Picking.Round(time.Second), got.Round(time.Second))
	if diff := got - want; diff > time.Second || diff < -time.Second {
		t.Errorf("ETA %v should be ride+customer %v when the ride dominates", got, want)
	}
	sum := cb.Picking + cb.ToBranch + cb.ToCustomer
	if got >= sum {
		t.Error("ETA equals the sum of all three legs; picking and the ride must overlap")
	}
}

func TestCourierIdleChargedWhenPickingIsSlow(t *testing.T) {
	e := testEngine()
	now := noon()
	near, _ := branchPair(4, 4)

	cb := e.Score(testOrder(now), near, testCourier("CR-AT", nearLoc, now), now)
	idle, ok := cb.Term("courier_idle")
	if !ok {
		t.Fatal("expected a courier_idle term when the courier arrives before picking finishes")
	}
	t.Logf("courier_idle raw=%.0fs contribution=%.0f note=%q", idle.Raw, idle.Contribution, idle.Note)
	if idle.Raw < 60 {
		t.Errorf("idle time %.0fs implausibly small", idle.Raw)
	}
}

func TestCustomerLegPricedAtDepartureTraffic(t *testing.T) {
	e := testEngine()
	near, _ := branchPair(4, 4)

	// Placed at 16:30, pickup lands past 17:00 -- inside the evening peak.
	early := time.Date(2026, 8, 24, 16, 30, 0, 0, domain.TR)
	// Placed at 12:00, pickup stays off-peak.
	mid := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)

	a := e.Score(testOrder(early), near, testCourier("CR-1", nearLoc, early), early)
	b := e.Score(testOrder(mid), near, testCourier("CR-1", nearLoc, mid), mid)
	t.Logf("16:30 order customer leg=%v | 12:00 order customer leg=%v",
		a.ToCustomer.Round(time.Second), b.ToCustomer.Round(time.Second))
	if a.ToCustomer <= b.ToCustomer {
		t.Error("a leg departing into the evening peak must be slower than an off-peak one")
	}
}

// --- hard constraints -----------------------------------------------------

func TestHardConstraints(t *testing.T) {
	now := noon()
	o := testOrder(now)
	near, _ := branchPair(4, 4)

	t.Run("out_of_service_zone", func(t *testing.T) {
		e := testEngine()
		tight := near
		tight.Branch.ServiceRadiusM = 200 // customer is ~850m away
		cb := e.Score(o, tight, testCourier("CR-1", nearLoc, now), now)
		assertRejected(t, cb, "out_of_service_zone")
	})

	t.Run("stock_missing", func(t *testing.T) {
		fs := newFakeStock()
		fs.withhold("NEAR", o.Lines[0].SKU)
		fs.withhold("NEAR", o.Lines[1].SKU)
		e := New(routing.NewAnalytic(), fs)
		cb := e.Score(o, near, testCourier("CR-1", nearLoc, now), now)
		assertRejected(t, cb, "stock_missing")
		if !strings.Contains(cb.Violations[0].Detail, "2 item") {
			t.Errorf("detail should count the missing items, got %q", cb.Violations[0].Detail)
		}
	})

	t.Run("branch_closed", func(t *testing.T) {
		e := testEngine()
		early := time.Date(2026, 8, 24, 6, 0, 0, 0, domain.TR) // before 08:00 opening
		cb := e.Score(testOrder(early), near, testCourier("CR-1", nearLoc, early), early)
		assertRejected(t, cb, "branch_closed")
	})

	t.Run("shift_end", func(t *testing.T) {
		e := testEngine()
		c := testCourier("CR-1", nearLoc, now)
		c.ShiftEnd = now.Add(3 * time.Minute) // cannot finish an ~11min pick
		cb := e.Score(o, near, c, now)
		assertRejected(t, cb, "shift_end")
	})
}

func assertRejected(t *testing.T, cb domain.CostBreakdown, rule string) {
	t.Helper()
	if cb.Feasible() {
		t.Fatalf("want rejection %q, candidate was accepted with score %.0f", rule, cb.Total)
	}
	if cb.Violations[0].Rule != rule {
		t.Fatalf("want rule %q, got %q", rule, cb.Violations[0].Rule)
	}
	if cb.Violations[0].Detail == "" {
		t.Error("rejection must carry a human-readable detail")
	}
	t.Logf("%s -> %s", rule, cb.Violations[0].Detail)
}

// --- ordering and explainability -----------------------------------------

// TestCandidateOrderIsTotalAndStable pins reproducibility: equal-scoring
// candidates must break ties deterministically, or two runs of the same seed can
// pick different couriers.
func TestCandidateOrderIsTotalAndStable(t *testing.T) {
	e := testEngine()
	now := noon()
	o := testOrder(now)
	near, far := branchPair(4, 4)

	// Two couriers at the identical location score identically.
	c1 := testCourier("CR-B", nearLoc, now)
	c2 := testCourier("CR-A", nearLoc, now)

	var first string
	for i := 0; i < 50; i++ {
		cands := e.Candidates(o, []BranchState{near, far}, []*domain.Courier{c1, c2}, now)
		key := cands[0].BranchID + "/" + cands[0].CourierID
		if i == 0 {
			first = key
			continue
		}
		if key != first {
			t.Fatalf("run %d picked %s, run 0 picked %s: tie-breaking is not deterministic", i, key, first)
		}
	}
	t.Logf("stable winner across 50 runs: %s", first)
}

func TestFeasibleCandidatesSortBeforeInfeasible(t *testing.T) {
	fs := newFakeStock()
	fs.withhold("NEAR", "S00")
	e := New(routing.NewAnalytic(), fs)
	now := noon()
	o := testOrder(now)
	near, far := branchPair(4, 4)

	cands := e.Candidates(o, []BranchState{near, far}, []*domain.Courier{testCourier("CR-1", nearLoc, now)}, now)
	seenInfeasible := false
	for _, c := range cands {
		if !c.Feasible() {
			seenInfeasible = true
			continue
		}
		if seenInfeasible {
			t.Fatal("a feasible candidate sorted after an infeasible one")
		}
	}
	dec := Explain(o, cands, "test", now, 5)
	t.Logf("summary: %s", dec.Summary)
	if dec.Infeasible != 1 {
		t.Errorf("want 1 infeasible candidate counted, got %d", dec.Infeasible)
	}
}

func TestExplainHandlesNoFeasibleOption(t *testing.T) {
	fs := newFakeStock()
	fs.withhold("NEAR", "S00")
	fs.withhold("FAR", "S00")
	e := New(routing.NewAnalytic(), fs)
	now := noon()
	o := testOrder(now)
	near, far := branchPair(4, 4)

	cands := e.Candidates(o, []BranchState{near, far}, []*domain.Courier{testCourier("CR-1", nearLoc, now)}, now)
	dec := Explain(o, cands, "test", now, 5)
	if dec.Chosen != nil {
		t.Fatal("want no choice when every candidate is infeasible")
	}
	t.Logf("summary: %s", dec.Summary)
	if !strings.Contains(dec.Summary, "No feasible") {
		t.Error("summary should state that nothing was feasible")
	}
	if dec.Infeasible != 2 {
		t.Errorf("want 2 infeasible, got %d", dec.Infeasible)
	}
}

// TestEveryTermCarriesANote keeps the explanation useful: a term with no note is
// a number nobody can act on.
func TestEveryTermCarriesANote(t *testing.T) {
	e := testEngine()
	now := noon()
	near, _ := branchPair(1, 4)
	near.Queue.Reserve(now, 20*time.Minute) // force load and queue terms to appear
	near.Queue.Reserve(now, 20*time.Minute)

	cb := e.Score(testOrder(now), near, testCourier("CR-1", farLoc, now), now)
	if !cb.Feasible() {
		t.Fatalf("unexpected rejection: %v", cb.Violations)
	}
	if len(cb.Terms) < 4 {
		t.Errorf("expected several cost terms, got %d", len(cb.Terms))
	}
	for _, term := range cb.Terms {
		if term.Note == "" {
			t.Errorf("term %q has no note", term.Name)
		}
		t.Logf("  %-18s raw=%9.1f%-4s w=%-5.2f -> %8.1f  %s",
			term.Name, term.Raw, term.Unit, term.Weight, term.Contribution, term.Note)
	}
}

// --- cold chain ------------------------------------------------------------

func frozenOrder(now time.Time) domain.Order {
	o := testOrder(now)
	o.Lines[0].Category = domain.CatFrozen
	return o
}

func chilledOrder(now time.Time) domain.Order {
	o := testOrder(now)
	o.Lines[0].Category = domain.CatChilled
	return o
}

// TestColdChainCapabilityIsEnforced pins the constraint in both directions: a
// branch without freezers must be eliminated for a frozen basket, and must still
// be eligible for everything it can actually hold. A one-sided test would pass
// just as happily on a branch filter that rejected every order.
func TestColdChainCapabilityIsEnforced(t *testing.T) {
	e := testEngine()
	now := noon()
	c := testCourier("CR-1", nearLoc, now)

	chilledOnly, frozenCapable := branchPair(4, 4)
	chilledOnly.Branch.ColdCapability = domain.ColdChilled
	frozenCapable.Branch.ColdCapability = domain.ColdFrozen

	t.Run("frozen basket rejected by a chilled-only branch", func(t *testing.T) {
		cb := e.Score(frozenOrder(now), chilledOnly, c, now)
		assertRejected(t, cb, "cold_chain_capability")
	})

	t.Run("frozen basket accepted by a freezer branch", func(t *testing.T) {
		if cb := e.Score(frozenOrder(now), frozenCapable, c, now); !cb.Feasible() {
			t.Fatalf("freezer branch should accept a frozen basket, got %v", cb.Violations)
		}
	})

	t.Run("chilled basket accepted by a chilled-only branch", func(t *testing.T) {
		if cb := e.Score(chilledOrder(now), chilledOnly, c, now); !cb.Feasible() {
			t.Fatalf("chilled branch should accept a chilled basket, got %v", cb.Violations)
		}
	})

	t.Run("ambient basket accepted by a chilled-only branch", func(t *testing.T) {
		if cb := e.Score(testOrder(now), chilledOnly, c, now); !cb.Feasible() {
			t.Fatalf("chilled branch should accept an ambient basket, got %v", cb.Violations)
		}
	})
}

// TestColdChainRoutesAroundTheIncapableBranch is the operational consequence:
// with a frozen basket the nearer branch is skipped in favour of a farther one
// that can hold it, and the explanation says so in words an operator can read.
func TestColdChainRoutesAroundTheIncapableBranch(t *testing.T) {
	e := testEngine()
	now := noon()
	near, far := branchPair(4, 4)
	near.Branch.ColdCapability = domain.ColdChilled // nearer, but no freezer
	far.Branch.ColdCapability = domain.ColdFrozen

	c := testCourier("CR-1", nearLoc, now)
	bs := []BranchState{near, far}

	// Ambient: proximity wins, as the baseline.
	ambient := e.Candidates(testOrder(now), bs, []*domain.Courier{c}, now)
	if ambient[0].BranchID != "NEAR" {
		t.Fatalf("ambient basket should go to the nearer branch, got %s", ambient[0].BranchID)
	}

	// Frozen: the nearer branch is not merely more expensive, it is ineligible.
	frozen := e.Candidates(frozenOrder(now), bs, []*domain.Courier{c}, now)
	if frozen[0].BranchID != "FAR" {
		t.Fatalf("frozen basket should route to the freezer branch, got %s", frozen[0].BranchID)
	}
	dec := Explain(frozenOrder(now), frozen, "test", now, 5)
	t.Logf("explanation: %s", dec.Summary)
	if !strings.Contains(dec.Summary, "cold_chain_capability") {
		t.Error("the summary should name cold_chain_capability among the eliminations")
	}
}

// TestStructurallyServableAccountsForColdChain guards the metrics rather than the
// dispatch. If servability ignored the new constraint, an order no branch could
// hold would be filed as a dispatch timeout and blamed on the policy.
func TestStructurallyServableAccountsForColdChain(t *testing.T) {
	e := testEngine()
	now := noon()
	near, far := branchPair(4, 4)
	near.Branch.ColdCapability = domain.ColdChilled
	far.Branch.ColdCapability = domain.ColdChilled // nobody has a freezer
	bs := []BranchState{near, far}

	ok, why := e.StructurallyServable(frozenOrder(now), bs, now)
	if ok {
		t.Fatal("a frozen basket must be unservable when no branch has a freezer")
	}
	t.Logf("reason: %s", why)
	if !strings.Contains(why, "frozen") {
		t.Errorf("the reason should mention the temperature class, got %q", why)
	}

	// The same fixture must still consider an ambient basket servable, or the
	// check is just rejecting everything.
	if ok, why := e.StructurallyServable(testOrder(now), bs, now); !ok {
		t.Errorf("ambient basket should be servable here, got %q", why)
	}
}

// --- cold chain time limit -------------------------------------------------

// TestColdChainTimeLimitBoundsTheDeliveryLegOnly pins what the limit measures.
// Charging it from order placement instead would penalise a long picking queue
// for melting risk it does not create -- the basket is in a freezer until pickup.
func TestColdChainTimeLimitBoundsTheDeliveryLegOnly(t *testing.T) {
	now := noon()
	near, _ := branchPair(1, 4)
	near.Branch.ColdCapability = domain.ColdFrozen

	// A long picking queue delays pickup by ~45 minutes but does not lengthen the
	// ride, so a limit shorter than the total wait must still accept the candidate.
	for i := 0; i < 3; i++ {
		near.Queue.Reserve(now, 15*time.Minute)
	}

	e := testEngine()
	e.ColdChain = ColdChainLimits{Frozen: 10 * time.Minute}
	cb := e.Score(frozenOrder(now), near, testCourier("CR-1", nearLoc, now), now)
	if !cb.Feasible() {
		t.Fatalf("limit should bound the ride, not the queue wait: %v", cb.Violations)
	}
	t.Logf("ride %v under the 10m limit while total wait is %v -- accepted",
		cb.ToCustomer.Round(time.Second), cb.ETA.Sub(now).Round(time.Second))

	// A limit below the actual ride must reject.
	e.ColdChain = ColdChainLimits{Frozen: 30 * time.Second}
	cb = e.Score(frozenOrder(now), near, testCourier("CR-1", nearLoc, now), now)
	assertRejected(t, cb, "cold_chain_time")
}

// TestColdChainLimitAppliesPerTier guards that a frozen limit does not silently
// bind chilled or ambient baskets.
func TestColdChainLimitAppliesPerTier(t *testing.T) {
	now := noon()
	near, _ := branchPair(4, 4)
	near.Branch.ColdCapability = domain.ColdFrozen
	c := testCourier("CR-1", nearLoc, now)

	e := testEngine()
	e.ColdChain = ColdChainLimits{Frozen: 30 * time.Second} // impossibly tight

	if cb := e.Score(frozenOrder(now), near, c, now); cb.Feasible() {
		t.Error("frozen basket should be rejected by a 30s frozen limit")
	}
	if cb := e.Score(chilledOrder(now), near, c, now); !cb.Feasible() {
		t.Errorf("chilled basket must be unaffected by the frozen limit: %v", cb.Violations)
	}
	if cb := e.Score(testOrder(now), near, c, now); !cb.Feasible() {
		t.Errorf("ambient basket must be unaffected by the frozen limit: %v", cb.Violations)
	}
}

func TestColdChainDisabledByDefault(t *testing.T) {
	if l := (ColdChainLimits{}); l.Enabled() {
		t.Error("zero limits must be disabled")
	}
	if got := testEngine().ColdChain; got.Enabled() {
		t.Errorf("a fresh engine must have the limit off, got %v", got)
	}
}

// testOrder's basket is 20 units (see its own definition); a courier capped
// below that must be rejected on vehicle_capacity.
func TestVehicleCapacityRejectsOversizedBasket(t *testing.T) {
	e := testEngine()
	near, _ := branchPair(2, 2)
	now := noon()

	c := testCourier("CR-1", nearLoc, now)
	c.VehicleType = domain.VehicleMoto
	c.MaxUnits = 5

	cb := e.Score(testOrder(now), near, c, now)
	assertRejected(t, cb, "vehicle_capacity")
}

// The "zero is off" backward-compat anchor: SpawnCouriers produces
// MaxUnits==0 for every courier today, and that must remain fully
// unconstrained -- the same basket that TestVehicleCapacityRejectsOversizedBasket
// rejects at MaxUnits=5 must be accepted at the zero value.
func TestVehicleCapacityZeroIsUnconstrained(t *testing.T) {
	e := testEngine()
	near, _ := branchPair(2, 2)
	now := noon()

	c := testCourier("CR-1", nearLoc, now) // MaxUnits left at its zero value
	if cb := e.Score(testOrder(now), near, c, now); !cb.Feasible() {
		t.Errorf("a courier with MaxUnits=0 must be unconstrained by basket size: %v", cb.Violations)
	}
}

// The "near" branch sits ~850m from customer (see nearLoc/customer above) --
// a 500m cap is tight enough to reject it.
func TestVehicleRangeRejectsFarDestination(t *testing.T) {
	e := testEngine()
	near, _ := branchPair(2, 2)
	now := noon()

	c := testCourier("CR-1", nearLoc, now)
	c.VehicleType = domain.VehicleMoto
	c.MaxRangeM = 500

	cb := e.Score(testOrder(now), near, c, now)
	assertRejected(t, cb, "vehicle_range")
}

// The "zero is off" backward-compat anchor, same discipline as
// TestVehicleCapacityZeroIsUnconstrained: MaxRangeM==0 (what SpawnCouriers
// and courierAt both produce) must never reject on distance.
func TestVehicleRangeZeroIsUnconstrained(t *testing.T) {
	e := testEngine()
	near, _ := branchPair(2, 2)
	now := noon()

	c := testCourier("CR-1", nearLoc, now) // MaxRangeM left at its zero value
	if cb := e.Score(testOrder(now), near, c, now); !cb.Feasible() {
		t.Errorf("a courier with MaxRangeM=0 must be unconstrained by distance: %v", cb.Violations)
	}
}

func findTerm(t *testing.T, cb domain.CostBreakdown, name string) domain.CostTerm {
	t.Helper()
	for _, term := range cb.Terms {
		if term.Name == name {
			return term
		}
	}
	t.Fatalf("no %q term in %+v", name, cb.Terms)
	return domain.CostTerm{}
}

// The backward-compat anchor: MotoDistanceMultiplier's zero value must price
// distance identically for a moto and for a van/unspecified courier at the
// same distance -- today's behaviour, and what every regression anchor was
// measured against.
func TestMotoDistanceMultiplierDisabledByDefault(t *testing.T) {
	e := testEngine()
	near, _ := branchPair(2, 2)
	now := noon()

	van := testCourier("CR-VAN", farLoc, now)
	moto := testCourier("CR-MOTO", farLoc, now)
	moto.VehicleType = domain.VehicleMoto

	wVan := findTerm(t, e.Score(testOrder(now), near, van, now), "courier_distance").Weight
	wMoto := findTerm(t, e.Score(testOrder(now), near, moto, now), "courier_distance").Weight
	if wVan != wMoto {
		t.Errorf("courier_distance weight differs with MotoDistanceMultiplier=0: van=%.4f moto=%.4f, want equal", wVan, wMoto)
	}
	if wMoto != e.Weights.CourierDistM {
		t.Errorf("moto weight = %.4f, want the plain CourierDistM (%.4f)", wMoto, e.Weights.CourierDistM)
	}
}

// With the multiplier set, an identical trip must cost a moto strictly more
// than a van -- this is the whole point of the field: make the assignment
// problem actually avoid sending a moto far, rather than treating every
// vehicle type as equally happy to ride the same distance.
func TestMotoDistanceMultiplierPenalizesMotoDistance(t *testing.T) {
	e := testEngine()
	e.Weights.MotoDistanceMultiplier = 3.0
	near, _ := branchPair(2, 2)
	now := noon()

	van := testCourier("CR-VAN", farLoc, now)
	moto := testCourier("CR-MOTO", farLoc, now)
	moto.VehicleType = domain.VehicleMoto

	vanCB := e.Score(testOrder(now), near, van, now)
	motoCB := e.Score(testOrder(now), near, moto, now)

	vanTerm := findTerm(t, vanCB, "courier_distance")
	motoTerm := findTerm(t, motoCB, "courier_distance")

	if motoTerm.Raw != vanTerm.Raw {
		t.Fatalf("van and moto rode different distances (%.0fm vs %.0fm); the two are not comparable", vanTerm.Raw, motoTerm.Raw)
	}
	if got, want := motoTerm.Weight, vanTerm.Weight*3; got != want {
		t.Errorf("moto courier_distance weight = %.4f, want %.4f (3x the van's)", got, want)
	}
	if motoCB.Total <= vanCB.Total {
		t.Errorf("moto total (%.0f) should score worse than an identical van trip (%.0f) once the multiplier is on",
			motoCB.Total, vanCB.Total)
	}
}
