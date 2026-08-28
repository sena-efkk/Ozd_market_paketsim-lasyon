package optimizer

import (
	"math"
	"testing"
	"time"

	"marketpaket/internal/branchops"
	"marketpaket/internal/domain"
	"marketpaket/internal/routing"
)

// --- fixtures ---------------------------------------------------------------

// tourStock satisfies inventory.Provider with everything in stock, so a tour
// test fails only on the thing it is testing.
type tourStock struct{}

func (tourStock) Missing(branchID string, skus []string) []string { return nil }
func (tourStock) Name(sku string) string                          { return sku }
func (tourStock) Price(sku string) float64                        { return 0 }

// gridRoutes is a routing provider with straight-line distance and a fixed
// speed, so expected durations are hand-computable and a sequencing assertion
// cannot be an artefact of a traffic table.
type gridRoutes struct{ kmh float64 }

func (g gridRoutes) Name() string { return "test-grid" }

func (g gridRoutes) Route(a, b domain.Point, _ time.Time) (routing.Leg, error) {
	d := domain.HaversineM(a, b)
	return routing.Leg{
		DistanceM: d,
		Duration:  time.Duration(d / (g.kmh * 1000 / 3600) * float64(time.Second)),
		Geometry:  []domain.Point{a, b},
	}, nil
}

func tourEngine(t *testing.T, limits TourLimits) *Engine {
	t.Helper()
	e := New(gridRoutes{kmh: 20}, tourStock{})
	e.Tours = limits
	// Zero picking overhead: these tests are about sequencing, and a picking
	// term shared by every ordering only adds noise to the expected numbers.
	e.Picking = branchops.PickingModel{}
	return e
}

func tourBranch(t *testing.T, loc domain.Point) BranchState {
	t.Helper()
	b := domain.Branch{
		ID: "BR-01", Name: "Test Branch", Loc: loc,
		ServiceRadiusM: 50_000,
		Pickers:        4,
		ColdCapability: domain.ColdFrozen,
		// OpenFrom/OpenTo are durations since midnight, not hour numbers: a bare
		// 24 here would mean 24 nanoseconds and close the branch permanently.
		OpenFrom: 0,
		OpenTo:   24 * time.Hour,
	}
	return BranchState{Branch: b, Queue: branchops.NewQueue(b.Pickers)}
}

func tourCourier(t *testing.T, loc domain.Point, shiftEnd time.Time) *domain.Courier {
	t.Helper()
	return &domain.Courier{
		ID: "C-01", Loc: loc, State: domain.CourierIdle,
		ShiftEnd: shiftEnd, HomeBranchID: "BR-01", SpeedKmh: 20,
	}
}

// eastOf returns a point offsetKm east of base, so a test can lay out
// destinations on a line and reason about ordering directly.
func eastOf(base domain.Point, km float64) domain.Point {
	degPerKm := 1.0 / (111.320 * math.Cos(base.Lat*math.Pi/180))
	return domain.Point{Lat: base.Lat, Lng: base.Lng + km*degPerKm}
}

func order(id string, dest domain.Point, placed time.Time, promise time.Duration, cat domain.Category) domain.Order {
	return domain.Order{
		ID: id, Dest: dest, PlacedAt: placed, PromiseBy: placed.Add(promise),
		Lines: []domain.OrderLine{{SKU: "SKU-1", Qty: 1, Category: cat}},
	}
}

// --- tests ------------------------------------------------------------------

// The exactness claim: k stops must mean k! orderings evaluated. If this drifts,
// the plan is a heuristic wearing an exact search's label.
func TestScoreTourEvaluatesEveryPermutation(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	b := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	e := tourEngine(t, DefaultTourLimits())
	c := tourCourier(t, b.Branch.Loc, now.Add(8*time.Hour))

	for stops, want := range map[int]int{1: 1, 2: 2, 3: 6} {
		var os []domain.Order
		for i := 0; i < stops; i++ {
			os = append(os, order(
				string(rune('A'+i)), eastOf(b.Branch.Loc, float64(i+1)),
				now, 90*time.Minute, domain.CatAmbient))
		}
		plan := e.ScoreTour(os, b, c, now)
		if !plan.Feasible() {
			t.Fatalf("%d stops: infeasible: %v", stops, plan.Cost.Violations)
		}
		if plan.Permutations != want {
			t.Errorf("%d stops: Permutations = %d, want %d (%d!)", stops, plan.Permutations, want, stops)
		}
		if len(plan.Sequence) != stops || len(plan.ETAs) != stops {
			t.Errorf("%d stops: Sequence/ETAs lengths are %d/%d", stops, len(plan.Sequence), len(plan.ETAs))
		}
	}
}

// With equal promises, nothing but geometry distinguishes the orderings, so the
// nearest-first sweep must win: it delivers the near customer sooner at no cost
// to the far one.
func TestScoreTourSequencesNearestFirstWhenPromisesAreEqual(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	b := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	e := tourEngine(t, DefaultTourLimits())
	c := tourCourier(t, b.Branch.Loc, now.Add(8*time.Hour))

	// Listed far-first on purpose, so passing cannot be input order surviving.
	os := []domain.Order{
		order("FAR", eastOf(b.Branch.Loc, 6), now, 90*time.Minute, domain.CatAmbient),
		order("NEAR", eastOf(b.Branch.Loc, 1), now, 90*time.Minute, domain.CatAmbient),
	}
	plan := e.ScoreTour(os, b, c, now)
	if !plan.Feasible() {
		t.Fatalf("infeasible: %v", plan.Cost.Violations)
	}
	if plan.Sequence[0] != "NEAR" {
		t.Fatalf("Sequence = %v, want NEAR first", plan.Sequence)
	}
}

// The headline design claim: the objective is the cost function, NOT distance.
//
// Geometry favours serving NEAR first (it is on the way). But NEAR's promise has
// nearly an hour of slack while URGENT is about to breach, and lateness is
// weighted 4x plain waiting. A minimum-distance sequencer delivers NEAR first
// and burns the promise; this one must not.
func TestScoreTourPrefersPromiseOverShorterDistance(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	b := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	e := tourEngine(t, DefaultTourLimits())
	c := tourCourier(t, b.Branch.Loc, now.Add(8*time.Hour))

	// Opposite directions and near-equal radius, so ordering barely moves summed
	// wait and the promise is what decides. NEAR is marginally closer, so
	// distance alone prefers serving it first. URGENT at 3.5km west is 10.5 min
	// away at 20 km/h, so its 15-minute promise is only reachable first.
	os := []domain.Order{
		order("NEAR", eastOf(b.Branch.Loc, 3), now, 90*time.Minute, domain.CatAmbient),
		order("URGENT", eastOf(b.Branch.Loc, -3.5), now, 15*time.Minute, domain.CatAmbient),
	}

	plan := e.ScoreTour(os, b, c, now)
	if !plan.Feasible() {
		t.Fatalf("infeasible: %v", plan.Cost.Violations)
	}
	if plan.Sequence[0] != "URGENT" {
		t.Fatalf("Sequence = %v, want URGENT first: the tightest promise must beat the shorter ride", plan.Sequence)
	}

	// Prove the trade was real rather than incidental: the chosen tour is
	// genuinely longer AND makes customers wait longer in total. It wins only
	// because it keeps a promise, which is the whole claim.
	nearFirst := e.walkTour(os, []int{0, 1}, b, c, now)
	urgentFirst := e.walkTour(os, []int{1, 0}, b, c, now)
	if urgentFirst.distanceM <= nearFirst.distanceM {
		t.Fatalf("test is not exercising the trade-off: urgent-first %.0fm is not longer than near-first %.0fm",
			urgentFirst.distanceM, nearFirst.distanceM)
	}
	if urgentFirst.cost >= nearFirst.cost {
		t.Fatalf("urgent-first should score cheaper despite being longer: %.0f vs %.0f",
			urgentFirst.cost, nearFirst.cost)
	}
}

// Cold chain is cumulative and per-stop: a frozen basket delivered last rides
// the whole tour. The search must therefore find the ordering that puts frozen
// first, rather than rejecting the bundle.
func TestScoreTourSequencesFrozenFirstToStayInsideColdLimit(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	b := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	e := tourEngine(t, DefaultTourLimits())
	e.ColdChain = ColdChainLimits{Frozen: 20 * time.Minute}
	c := tourCourier(t, b.Branch.Loc, now.Add(8*time.Hour))

	// Both 4 km out but in opposite directions, so ordering barely changes
	// distance and the cold limit is what decides. Ambient listed first.
	os := []domain.Order{
		order("AMBIENT", eastOf(b.Branch.Loc, 4), now, 120*time.Minute, domain.CatAmbient),
		order("FROZEN", eastOf(b.Branch.Loc, -4), now, 120*time.Minute, domain.CatFrozen),
	}

	plan := e.ScoreTour(os, b, c, now)
	if !plan.Feasible() {
		t.Fatalf("infeasible, but a frozen-first ordering exists: %v", plan.Cost.Violations)
	}
	if plan.Sequence[0] != "FROZEN" {
		t.Fatalf("Sequence = %v, want FROZEN first to stay inside the cold-chain limit", plan.Sequence)
	}
}

// When NO ordering can keep a frozen basket inside its limit, the bundle must be
// rejected with the specific cumulative reason -- not a bare "infeasible", and
// not silently accepted.
func TestScoreTourRejectsBundleNoOrderingCanKeepCold(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	b := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	e := tourEngine(t, DefaultTourLimits())
	e.ColdChain = ColdChainLimits{Frozen: 5 * time.Minute} // 20km/h => under ~1.7km
	c := tourCourier(t, b.Branch.Loc, now.Add(8*time.Hour))

	os := []domain.Order{
		order("FROZEN-A", eastOf(b.Branch.Loc, 6), now, 120*time.Minute, domain.CatFrozen),
		order("FROZEN-B", eastOf(b.Branch.Loc, -6), now, 120*time.Minute, domain.CatFrozen),
	}

	plan := e.ScoreTour(os, b, c, now)
	if plan.Feasible() {
		t.Fatal("bundle accepted although no ordering can keep either frozen basket inside 5m")
	}
	if plan.Cost.Violations[0].Rule != "cold_chain_time" {
		t.Fatalf("violation = %q, want cold_chain_time (the specific cumulative reason)",
			plan.Cost.Violations[0].Rule)
	}
	if plan.Permutations != 2 {
		t.Errorf("Permutations = %d, want 2: every ordering must be tried before rejecting", plan.Permutations)
	}
}

// Handover must delay ETAs. At zero it would make bundling look free, which is
// the specific way this measurement could flatter itself.
func TestScoreTourHandoverDelaysEveryStop(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	b := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	c := tourCourier(t, b.Branch.Loc, now.Add(8*time.Hour))
	os := []domain.Order{
		order("A", eastOf(b.Branch.Loc, 1), now, 120*time.Minute, domain.CatAmbient),
		order("B", eastOf(b.Branch.Loc, 2), now, 120*time.Minute, domain.CatAmbient),
	}

	noHandover := tourEngine(t, TourLimits{MaxStops: 3, MaxUnits: 45})
	withHandover := tourEngine(t, TourLimits{MaxStops: 3, MaxUnits: 45, Handover: 3 * time.Minute})

	a := noHandover.ScoreTour(os, b, c, now)
	h := withHandover.ScoreTour(os, b, c, now)
	if !a.Feasible() || !h.Feasible() {
		t.Fatalf("infeasible: %v / %v", a.Cost.Violations, h.Cost.Violations)
	}

	// Two stops, 3 min each: the first stop is delayed once, the last twice.
	if got, want := h.ETAs[0].Sub(a.ETAs[0]), 3*time.Minute; got != want {
		t.Errorf("first stop delayed by %s, want %s", got, want)
	}
	if got, want := h.ETAs[1].Sub(a.ETAs[1]), 6*time.Minute; got != want {
		t.Errorf("last stop delayed by %s, want %s", got, want)
	}
	if h.Cost.Total <= a.Cost.Total {
		t.Errorf("handover did not raise the cost: %.0f vs %.0f", h.Cost.Total, a.Cost.Total)
	}
}

// Handover is inside customer_wait; charging it again would double-count the one
// term that decides whether an extra stop pays.
func TestScoreTourHandoverTermIsInformationalOnly(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	b := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	e := tourEngine(t, DefaultTourLimits())
	c := tourCourier(t, b.Branch.Loc, now.Add(8*time.Hour))
	os := []domain.Order{
		order("A", eastOf(b.Branch.Loc, 1), now, 120*time.Minute, domain.CatAmbient),
		order("B", eastOf(b.Branch.Loc, 2), now, 120*time.Minute, domain.CatAmbient),
	}

	plan := e.ScoreTour(os, b, c, now)
	term, ok := plan.Cost.Term("handover_info")
	if !ok {
		t.Fatal("handover_info term missing: a reviewer cannot see how much wait is doorsteps")
	}
	if term.Weight != 0 || term.Contribution != 0 {
		t.Errorf("handover_info weight=%v contribution=%v, want both 0", term.Weight, term.Contribution)
	}
	if want := (2 * 2 * time.Minute).Seconds(); term.Raw != want {
		t.Errorf("handover_info raw = %v, want %v", term.Raw, want)
	}
}

// What bundling actually trades, measured. It is NOT a customer-side win: the
// second and third customer wait through every earlier ride and handover, so
// cost per order goes UP against the same three orders each carried by its own
// courier. The win is fleet-side -- roughly a third of the delivery distance.
//
// This test exists to stop a later reader "fixing" the rising per-order cost as
// though it were a bug. It is the mechanism, and it is why bundling can only
// pay off when couriers are the binding constraint rather than customers'
// patience. Faz 5's demand sweep is what decides whether that regime is ever
// reached in this scenario.
func TestBundlingRaisesPerOrderCostButCutsDistance(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	b := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	e := tourEngine(t, DefaultTourLimits())
	c := tourCourier(t, b.Branch.Loc, now.Add(8*time.Hour))

	// Three customers clustered 5km out, 200m apart: the best case for bundling.
	dests := []float64{5, 5.2, 5.4}
	ids := []string{"A", "B", "C"}
	var bundle []domain.Order
	for i, km := range dests {
		bundle = append(bundle, order(ids[i], eastOf(b.Branch.Loc, km), now, 120*time.Minute, domain.CatAmbient))
	}

	bp := e.ScoreTour(bundle, b, c, now)
	if !bp.Feasible() {
		t.Fatalf("bundle infeasible: %v", bp.Cost.Violations)
	}

	// Each order served alone, by its own courier, all starting now.
	var soloTotal, soloDistance float64
	for _, o := range bundle {
		sp := e.ScoreTour([]domain.Order{o}, b, c, now)
		if !sp.Feasible() {
			t.Fatalf("solo %s infeasible: %v", o.ID, sp.Cost.Violations)
		}
		soloTotal += sp.Cost.Total
		soloDistance += sp.DistanceM
	}

	if bp.DistanceM >= soloDistance {
		t.Errorf("bundling did not cut distance: %.0fm bundled vs %.0fm as three trips",
			bp.DistanceM, soloDistance)
	}
	// The fleet saving should be large, not marginal, for destinations this close.
	if saved := 1 - bp.DistanceM/soloDistance; saved < 0.5 {
		t.Errorf("distance saving is only %.0f%%, expected over 50%% for 200m-apart stops", saved*100)
	}
	// And the honest other half: customers pay for it.
	if bp.Cost.Total <= soloTotal {
		t.Errorf("bundled total %.0f is not above three parallel trips %.0f; "+
			"the customer-side cost of bundling has gone missing", bp.Cost.Total, soloTotal)
	}
}

func TestScoreTourEnforcesCapacityAndStopCaps(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	b := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	c := tourCourier(t, b.Branch.Loc, now.Add(8*time.Hour))

	mk := func(id string, qty int) domain.Order {
		o := order(id, eastOf(b.Branch.Loc, 1), now, 120*time.Minute, domain.CatAmbient)
		o.Lines = []domain.OrderLine{{SKU: "SKU-1", Qty: qty, Category: domain.CatAmbient}}
		return o
	}

	t.Run("stops", func(t *testing.T) {
		e := tourEngine(t, TourLimits{MaxStops: 2, MaxUnits: 1000})
		plan := e.ScoreTour([]domain.Order{mk("A", 1), mk("B", 1), mk("C", 1)}, b, c, now)
		if plan.Feasible() {
			t.Fatal("3 stops accepted under a 2-stop limit")
		}
		if plan.Cost.Violations[0].Rule != "tour_max_stops" {
			t.Errorf("violation = %q, want tour_max_stops", plan.Cost.Violations[0].Rule)
		}
	})

	t.Run("units", func(t *testing.T) {
		e := tourEngine(t, TourLimits{MaxStops: 3, MaxUnits: 10})
		plan := e.ScoreTour([]domain.Order{mk("A", 6), mk("B", 6)}, b, c, now)
		if plan.Feasible() {
			t.Fatal("12 units accepted under a 10-unit capacity")
		}
		if plan.Cost.Violations[0].Rule != "tour_capacity" {
			t.Errorf("violation = %q, want tour_capacity", plan.Cost.Violations[0].Rule)
		}
	})
}

// A courier-specific cap must bind independently of the fleet-wide
// tour_capacity above -- a single small-capacity courier can reject a bundle
// that the global TourLimits.MaxUnits would happily allow.
func TestScoreTourRespectsPerCourierCapacity(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	b := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	e := tourEngine(t, TourLimits{MaxStops: 3, MaxUnits: 1000}) // fleet-wide cap far above what's tested

	c := tourCourier(t, b.Branch.Loc, now.Add(8*time.Hour))
	c.VehicleType = domain.VehicleMoto
	c.MaxUnits = 10

	mk := func(id string, qty int) domain.Order {
		o := order(id, eastOf(b.Branch.Loc, 1), now, 120*time.Minute, domain.CatAmbient)
		o.Lines = []domain.OrderLine{{SKU: "SKU-1", Qty: qty, Category: domain.CatAmbient}}
		return o
	}

	plan := e.ScoreTour([]domain.Order{mk("A", 6), mk("B", 6)}, b, c, now) // 12 units, under the fleet cap
	if plan.Feasible() {
		t.Fatal("12 units accepted by a courier capped at 10 units")
	}
	if plan.Cost.Violations[0].Rule != "vehicle_capacity" {
		t.Errorf("violation = %q, want vehicle_capacity", plan.Cost.Violations[0].Rule)
	}
}

// The backward-compat anchor at tour level: a courier with MaxUnits==0 (what
// tourCourier and SpawnCouriers both produce today) must be unconstrained by
// basket size, even for a bundle the fleet-wide cap alone would also allow.
func TestScoreTourZeroCourierCapacityUnconstrained(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	b := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	e := tourEngine(t, TourLimits{MaxStops: 3, MaxUnits: 1000})
	c := tourCourier(t, b.Branch.Loc, now.Add(8*time.Hour)) // MaxUnits left at its zero value

	mk := func(id string, qty int) domain.Order {
		o := order(id, eastOf(b.Branch.Loc, 1), now, 120*time.Minute, domain.CatAmbient)
		o.Lines = []domain.OrderLine{{SKU: "SKU-1", Qty: qty, Category: domain.CatAmbient}}
		return o
	}

	plan := e.ScoreTour([]domain.Order{mk("A", 6), mk("B", 6)}, b, c, now)
	if !plan.Feasible() {
		t.Errorf("a courier with MaxUnits=0 must be unconstrained by basket size: %v", plan.Cost.Violations)
	}
}

// The hard range cutoff must bind independently of capacity -- a courier
// well under the fleet's unit and stop caps can still be rejected purely on
// distance, and rejecting ONE stop must fail the whole tour (the courier
// still has to ride out to every destination in it).
func TestScoreTourRespectsPerCourierRange(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	b := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	e := tourEngine(t, TourLimits{MaxStops: 3, MaxUnits: 1000})

	c := tourCourier(t, b.Branch.Loc, now.Add(8*time.Hour))
	c.VehicleType = domain.VehicleMoto
	c.MaxRangeM = 2000 // 2km

	near := order("NEAR", eastOf(b.Branch.Loc, 1), now, 120*time.Minute, domain.CatAmbient)
	far := order("FAR", eastOf(b.Branch.Loc, 5), now, 120*time.Minute, domain.CatAmbient) // 5km, over the cap

	plan := e.ScoreTour([]domain.Order{near, far}, b, c, now)
	if plan.Feasible() {
		t.Fatal("a tour with one stop 5km out was accepted by a courier capped at 2km")
	}
	if plan.Cost.Violations[0].Rule != "vehicle_range" {
		t.Errorf("violation = %q, want vehicle_range", plan.Cost.Violations[0].Rule)
	}
}

// The backward-compat anchor at tour level: MaxRangeM==0 (what tourCourier
// and SpawnCouriers both produce) must be unconstrained by distance.
func TestScoreTourZeroCourierRangeUnconstrained(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	b := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	e := tourEngine(t, TourLimits{MaxStops: 3, MaxUnits: 1000})
	c := tourCourier(t, b.Branch.Loc, now.Add(8*time.Hour)) // MaxRangeM left at its zero value

	near := order("NEAR", eastOf(b.Branch.Loc, 1), now, 120*time.Minute, domain.CatAmbient)
	far := order("FAR", eastOf(b.Branch.Loc, 5), now, 120*time.Minute, domain.CatAmbient)

	plan := e.ScoreTour([]domain.Order{near, far}, b, c, now)
	if !plan.Feasible() {
		t.Errorf("a courier with MaxRangeM=0 must be unconstrained by distance: %v", plan.Cost.Violations)
	}
}

// A one-order tour must reproduce Score's numbers. This is the compatibility
// anchor for the whole feature: if the two disagree, then simply enabling
// bundling would move every measured result even for orders that never got
// bundled, and no comparison would mean anything.
func TestScoreTourOnOneOrderMatchesScore(t *testing.T) {
	now := time.Date(2026, 8, 24, 17, 30, 0, 0, domain.TR)
	b := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	// Handover zero: Score has no doorstep concept, so it is the only setting
	// under which the two can agree by construction.
	e := tourEngine(t, TourLimits{MaxStops: 3, MaxUnits: 1000})
	c := tourCourier(t, b.Branch.Loc, now.Add(8*time.Hour))
	o := order("A", eastOf(b.Branch.Loc, 4), now, 45*time.Minute, domain.CatAmbient)

	single := e.Score(o, b, c, now)
	plan := e.ScoreTour([]domain.Order{o}, b, c, now)
	if !single.Feasible() || !plan.Feasible() {
		t.Fatalf("infeasible: %v / %v", single.Violations, plan.Cost.Violations)
	}

	if !plan.Cost.ETA.Equal(single.ETA) {
		t.Errorf("ETA: tour %s vs score %s", plan.Cost.ETA, single.ETA)
	}
	if plan.Cost.PromiseSlack != single.PromiseSlack {
		t.Errorf("PromiseSlack: tour %s vs score %s", plan.Cost.PromiseSlack, single.PromiseSlack)
	}
	if math.Abs(plan.Cost.Total-single.Total) > 0.5 {
		t.Errorf("Total: tour %.2f vs score %.2f", plan.Cost.Total, single.Total)
	}
	if plan.Cost.ToBranch != single.ToBranch {
		t.Errorf("ToBranch: tour %s vs score %s", plan.Cost.ToBranch, single.ToBranch)
	}
	if plan.Cost.ToCustomer != single.ToCustomer {
		t.Errorf("ToCustomer: tour %s vs score %s", plan.Cost.ToCustomer, single.ToCustomer)
	}
}

func TestScoreTourRejectsEmptyBundle(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	b := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	e := tourEngine(t, DefaultTourLimits())
	c := tourCourier(t, b.Branch.Loc, now.Add(8*time.Hour))

	plan := e.ScoreTour(nil, b, c, now)
	if plan.Feasible() {
		t.Fatal("empty bundle accepted")
	}
	if plan.CostPerOrder() != Infeasible {
		t.Errorf("CostPerOrder() = %v on an empty bundle, want Infeasible", plan.CostPerOrder())
	}
}

func TestPermutationsAreCompleteAndDistinct(t *testing.T) {
	for n := 1; n <= 4; n++ {
		perms := permutations(n)
		want := 1
		for i := 2; i <= n; i++ {
			want *= i
		}
		if len(perms) != want {
			t.Fatalf("n=%d: %d permutations, want %d", n, len(perms), want)
		}
		seen := map[string]bool{}
		for _, p := range perms {
			key := ""
			for _, v := range p {
				key += string(rune('0' + v))
			}
			if seen[key] {
				t.Fatalf("n=%d: duplicate permutation %v", n, p)
			}
			seen[key] = true
			if len(p) != n {
				t.Fatalf("n=%d: permutation %v has wrong length", n, p)
			}
		}
	}
}
