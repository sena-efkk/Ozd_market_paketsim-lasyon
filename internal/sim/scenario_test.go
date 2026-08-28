package sim

import (
	"encoding/json"
	"testing"
	"time"

	"marketpaket/internal/domain"
	"marketpaket/internal/metrics"
	"marketpaket/internal/optimizer"
)

func testConfig() Config {
	c := DefaultConfig()
	c.DataDir = "../../data"
	c.Hours = 2 // keep the suite fast; 2h of the evening peak still separates policies
	return c
}

// TestScenarioIsDeterministic is the load-bearing guarantee of the project. Every
// comparison rests on two runs differing only in policy, so a run that cannot
// reproduce itself makes every number meaningless.
func TestScenarioIsDeterministic(t *testing.T) {
	cfg := testConfig()

	run := func() []byte {
		sc, err := NewScenario(cfg)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(sc.Run())
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	a, b := run(), run()
	if string(a) != string(b) {
		t.Fatal("two runs of the same config produced different reports")
	}

	cfg.Seed = 999
	if string(run()) == string(a) {
		t.Fatal("changing the seed did not change the result; randomness is not wired to the seed")
	}
	t.Logf("report reproduces byte-identically (%d bytes)", len(a))
}

// TestPolicyDoesNotPerturbDemand pins the fairness of the comparison: switching
// policy must not alter a single order. If it did, the two runs would be
// different scenarios and the table would be meaningless.
func TestPolicyDoesNotPerturbDemand(t *testing.T) {
	orders := func(policy string) []domain.Order {
		cfg := testConfig()
		cfg.Policy = policy
		sc, err := NewScenario(cfg)
		if err != nil {
			t.Fatal(err)
		}
		sc.Run()
		var out []domain.Order
		for _, o := range sc.World.Orders() {
			// Only the demand-generated fields; fulfilment fields legitimately differ.
			out = append(out, domain.Order{
				ID: o.ID, Dest: o.Dest, Lines: o.Lines,
				PlacedAt: o.PlacedAt, PromiseBy: o.PromiseBy,
			})
		}
		return out
	}

	g, err := json.Marshal(orders("greedy"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(orders("batched"))
	if err != nil {
		t.Fatal(err)
	}
	if string(g) != string(b) {
		t.Fatal("greedy and batched saw different order streams on the same seed")
	}
	t.Log("both policies see an identical order stream")
}

// TestBatchedWinsUnderContention guards the headline finding. A small fleet makes
// couriers scarce, which is the only condition under which trading assignments
// globally can pay for the window's latency.
func TestBatchedWinsUnderContention(t *testing.T) {
	// 6 couriers puts this 2h window at ~73% fleet utilisation. The number is not
	// guessed: it is re-derived with `go run ./cmd/sim -sweep -hours 2` whenever
	// the seed data changes, because branch positions, service radii, picker
	// capacity and the cold-chain constraint all move the contention point.
	// Re-derived 2026-08-24 (was 7 couriers / ~75%) after branches.json's
	// coordinates were corrected against real geocoded addresses -- two branches
	// (BR-04, BR-07) moved 2-4km, which shortened trips enough to shift where the
	// fleet saturates.
	const couriers = 6
	base, alt := runPair(t, couriers)
	d := (alt.OnTimeOfPlaced - base.OnTimeOfPlaced) * 100
	t.Logf("%d couriers (%.0f%% busy): greedy %.1f%% on-time, batched %.1f%% (%+.1f pts), p90 %.0fm -> %.0fm",
		couriers, base.CourierUtilisation*100, base.OnTimeOfPlaced*100, alt.OnTimeOfPlaced*100, d,
		base.P90Delivery.Minutes(), alt.P90Delivery.Minutes())

	if base.CourierUtilisation < 0.70 {
		t.Fatalf("fixture is not contended: fleet only %.0f%% busy", base.CourierUtilisation*100)
	}
	if d <= 5 {
		t.Errorf("batching should win clearly under contention, got %+.1f points", d)
	}
	if alt.P90Delivery >= base.P90Delivery {
		t.Errorf("batching should cut p90 under contention: %v -> %v", base.P90Delivery, alt.P90Delivery)
	}
}

// TestGreedyWinsWhenFleetIsIdle is the honest converse, and just as important to
// pin. The batching window is pure added latency when nothing is contended, and a
// harness that could only ever confirm the new policy would not be a measurement.
func TestGreedyWinsWhenFleetIsIdle(t *testing.T) {
	const couriers = 32 // ~39% utilisation in this 2h window; see -sweep -hours 2
	base, alt := runPair(t, couriers)
	d := (alt.OnTimeOfPlaced - base.OnTimeOfPlaced) * 100
	t.Logf("%d couriers (%.0f%% busy): greedy %.1f%% on-time, batched %.1f%% (%+.1f pts)",
		couriers, base.CourierUtilisation*100, base.OnTimeOfPlaced*100, alt.OnTimeOfPlaced*100, d)

	if base.CourierUtilisation > 0.60 {
		t.Skipf("fixture is more contended than intended (%.0f%% busy); widen the fleet",
			base.CourierUtilisation*100)
	}
	if d > 1 {
		t.Errorf("batching should not win on an idle fleet, got %+.1f points; "+
			"either the window costs nothing (suspicious) or the fixture is contended", d)
	}
}

// TestServiceCeilingIsNotBindingByDefault guards against the failure that
// silently caps every result: orders no branch can fulfil. If the ceiling drops,
// adding couriers stops helping and the two policies converge for reasons that
// have nothing to do with dispatch.
func TestServiceCeilingIsNotBindingByDefault(t *testing.T) {
	cfg := testConfig()
	cfg.Couriers = 32
	sc, err := NewScenario(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rep := sc.Run()
	t.Logf("service ceiling %.1f%% (%d of %d orders unservable), actual service %.1f%%",
		rep.ServiceCeiling*100, rep.DroppedUnservable, rep.Spawned, rep.ServiceRate*100)

	if rep.ServiceCeiling < 0.95 {
		t.Errorf("service ceiling is only %.1f%%: %d orders cannot be fulfilled by any branch. "+
			"Assortment gaps or service radii are too tight, and no policy change can fix it.",
			rep.ServiceCeiling*100, rep.DroppedUnservable)
	}
}

// TestVehicleCapacityKeepsOversizedBasketsOffSmallCapacityCouriers is the
// opt-in acceptance test for FleetMix: a heterogeneous fleet actually keeps
// large baskets off small-capacity couriers over a real run, not just in the
// unit-level Score/ScoreTour tests in internal/optimizer.
func TestVehicleCapacityKeepsOversizedBasketsOffSmallCapacityCouriers(t *testing.T) {
	cfg := testConfig()
	cfg.Policy = "greedy"
	cfg.FleetMix = []FleetSpec{
		{VehicleType: domain.VehicleMoto, SpeedKmh: cfg.CourierKmh, MaxUnits: 8, Count: 4},
		{VehicleType: domain.VehicleVan, SpeedKmh: cfg.CourierKmh, MaxUnits: 0, Count: 4},
	}
	sc, err := NewScenario(cfg)
	if err != nil {
		t.Fatal(err)
	}
	sc.Run()

	var checked, oversizedSeen int
	for _, o := range sc.World.Orders() {
		if o.CourierID == "" {
			continue
		}
		c, ok := sc.World.Courier(o.CourierID)
		if !ok {
			t.Fatalf("order %s assigned to unknown courier %s", o.ID, o.CourierID)
		}
		checked++
		if c.MaxUnits > 0 && o.ItemCount() > c.MaxUnits {
			t.Errorf("order %s (%d units) assigned to courier %s (%s), capped at %d units",
				o.ID, o.ItemCount(), c.ID, c.VehicleType, c.MaxUnits)
		}
		if o.ItemCount() > 8 {
			oversizedSeen++
		}
	}
	if checked == 0 {
		t.Fatal("no order was ever assigned; the test proves nothing")
	}
	if oversizedSeen == 0 {
		t.Fatal("no basket exceeded the moto's 8-unit cap; the test never exercised the constraint")
	}
	t.Logf("%d assigned orders checked, %d exceeded the moto cap and were confirmed van-only", checked, oversizedSeen)
}

func runPair(t *testing.T, couriers int) (base, alt struct {
	OnTimeOfPlaced     float64
	CourierUtilisation float64
	P90Delivery        time.Duration
}) {
	t.Helper()
	get := func(policy string) struct {
		OnTimeOfPlaced     float64
		CourierUtilisation float64
		P90Delivery        time.Duration
	} {
		cfg := testConfig()
		cfg.Policy, cfg.Couriers = policy, couriers
		sc, err := NewScenario(cfg)
		if err != nil {
			t.Fatal(err)
		}
		r := sc.Run()
		return struct {
			OnTimeOfPlaced     float64
			CourierUtilisation float64
			P90Delivery        time.Duration
		}{r.OnTimeOfPlaced, r.CourierUtilisation, r.P90Delivery}
	}
	return get("greedy"), get("batched")
}

// TestColdChainLimitOf25MinutesIsCurrentlyFree turns a measurement into a
// tripwire.
//
// A 25-minute frozen cold-chain limit was expected to be expensive, and measuring
// it showed the opposite: on this geography it costs nothing at all, because the
// branch-to-doorstep leg runs p50 ~10min / p90 ~18min and only about 2 deliveries
// in 125 exceed 25 minutes -- all of which the dispatcher can route to a nearer
// branch instead.
//
// That is a property of the current geography and travel model, NOT a law. When a
// road-network provider replaces the analytic one, legs get longer and this may
// start binding. This test exists so that shows up as a failure here rather than
// as an unexplained drop in service rate later.
func TestColdChainLimitOf25MinutesIsCurrentlyFree(t *testing.T) {
	run := func(limit time.Duration) metrics.Report {
		cfg := testConfig()
		cfg.Couriers = 24 // enough fleet that capacity is not the binding constraint
		cfg.ColdChain = optimizer.ColdChainLimits{Frozen: limit}
		sc, err := NewScenario(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return sc.Run()
	}

	off := run(0)
	at25 := run(25 * time.Minute)

	t.Logf("no limit: on-time %.1f%% service %.1f%% ceiling %.1f%%",
		off.OnTimeOfPlaced*100, off.ServiceRate*100, off.ServiceCeiling*100)
	t.Logf("25m     : on-time %.1f%% service %.1f%% ceiling %.1f%%",
		at25.OnTimeOfPlaced*100, at25.ServiceRate*100, at25.ServiceCeiling*100)

	if at25.OnTimeOfPlaced != off.OnTimeOfPlaced || at25.ServiceRate != off.ServiceRate {
		t.Errorf("a 25m frozen limit now costs something: on-time %.1f%%->%.1f%%, service %.1f%%->%.1f%%. "+
			"Re-measure with `-coldfrozen` across thresholds and update the README table before assuming it is still free.",
			off.OnTimeOfPlaced*100, at25.OnTimeOfPlaced*100, off.ServiceRate*100, at25.ServiceRate*100)
	}
	if at25.DroppedUnservable != 0 {
		t.Errorf("a 25m limit made %d order(s) structurally unservable", at25.DroppedUnservable)
	}
}

// TestTightColdChainLimitDoesBite is the other half: the constraint must be
// capable of costing something, or the test above is only proving it is inert.
func TestTightColdChainLimitDoesBite(t *testing.T) {
	cfg := testConfig()
	cfg.Couriers = 24
	cfg.ColdChain = optimizer.ColdChainLimits{Frozen: 5 * time.Minute}
	sc, err := NewScenario(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rep := sc.Run()
	t.Logf("5m limit: on-time %.1f%% service %.1f%% ceiling %.1f%% unservable %d",
		rep.OnTimeOfPlaced*100, rep.ServiceRate*100, rep.ServiceCeiling*100, rep.DroppedUnservable)

	if rep.ServiceCeiling >= 1.0 {
		t.Error("a 5-minute frozen limit should put some frozen baskets out of reach entirely")
	}
}
