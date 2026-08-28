package sim

import (
	"testing"
	"time"

	"marketpaket/internal/domain"
)

// TestSpawnCouriersProducesUnconstrainedFleet asserts the exact contract the
// regression anchors (TestBatchedWinsUnderContention, TestGreedyWinsWhenFleetIsIdle)
// depend on: SpawnCouriers must never produce a VehicleType or a MaxUnits, so
// the vehicle_capacity hard constraint (internal/optimizer) can never fire for
// a scenario that does not opt into FleetMix.
func TestSpawnCouriersProducesUnconstrainedFleet(t *testing.T) {
	s := loadSeed(t)
	w := NewWorld(s)
	shiftEnd := domain.DefaultStart.Add(8 * time.Hour)
	SpawnCouriers(w, 6, shiftEnd, 30)

	for _, c := range w.Couriers() {
		if c.VehicleType != domain.VehicleUnspecified {
			t.Errorf("courier %s: VehicleType = %q, want unspecified", c.ID, c.VehicleType)
		}
		if c.MaxUnits != 0 {
			t.Errorf("courier %s: MaxUnits = %d, want 0 (unconstrained)", c.ID, c.MaxUnits)
		}
	}
}

// TestSpawnFleetDistributesByBranchRoundRobin checks determinism and correct
// per-spec attribute assignment: every courier in a FleetSpec's slice carries
// that spec's VehicleType/MaxUnits, ids are sequential across the whole mix,
// and branch assignment is the same round-robin index SpawnCouriers uses.
func TestSpawnFleetDistributesByBranchRoundRobin(t *testing.T) {
	s := loadSeed(t)
	w := NewWorld(s)
	branches := w.Branches()
	if len(branches) < 2 {
		t.Fatal("test needs at least two branches to prove round-robin distribution")
	}
	shiftEnd := domain.DefaultStart.Add(8 * time.Hour)

	mix := []FleetSpec{
		{VehicleType: domain.VehicleVan, SpeedKmh: 30, MaxUnits: 60, Count: 2},
		{VehicleType: domain.VehicleMoto, SpeedKmh: 30, MaxUnits: 15, Count: 3},
	}
	SpawnFleet(w, mix, shiftEnd)

	couriers := w.Couriers()
	if len(couriers) != 5 {
		t.Fatalf("got %d couriers, want 5 (2 van + 3 moto)", len(couriers))
	}
	for i, c := range couriers {
		wantBranch := branches[i%len(branches)]
		if c.HomeBranchID != wantBranch.ID {
			t.Errorf("courier %d (%s): home branch = %s, want %s (round-robin index %d)",
				i, c.ID, c.HomeBranchID, wantBranch.ID, i)
		}
	}
	for i := 0; i < 2; i++ {
		if got := couriers[i].VehicleType; got != domain.VehicleVan {
			t.Errorf("courier %d: VehicleType = %q, want van", i, got)
		}
		if got := couriers[i].MaxUnits; got != 60 {
			t.Errorf("courier %d: MaxUnits = %d, want 60", i, got)
		}
	}
	for i := 2; i < 5; i++ {
		if got := couriers[i].VehicleType; got != domain.VehicleMoto {
			t.Errorf("courier %d: VehicleType = %q, want moto", i, got)
		}
		if got := couriers[i].MaxUnits; got != 15 {
			t.Errorf("courier %d: MaxUnits = %d, want 15", i, got)
		}
	}

	// Determinism: two spawns of the same mix into fresh worlds must agree.
	w2 := NewWorld(s)
	SpawnFleet(w2, mix, shiftEnd)
	c2 := w2.Couriers()
	for i := range couriers {
		if couriers[i].ID != c2[i].ID || couriers[i].Plate != c2[i].Plate {
			t.Fatalf("courier %d differs between two spawns of the same mix: %s/%s vs %s/%s",
				i, couriers[i].ID, couriers[i].Plate, c2[i].ID, c2[i].Plate)
		}
	}
}

// TestLargestMotoCapacity pins scenario.go's derivation of VehicleAware's
// dispatch-timing split from a configured fleet mix.
func TestLargestMotoCapacity(t *testing.T) {
	if _, ok := largestMotoCapacity(nil); ok {
		t.Error("no moto in the mix must report ok=false, leaving the caller's own default")
	}
	if _, ok := largestMotoCapacity([]FleetSpec{{VehicleType: domain.VehicleVan, MaxUnits: 60, Count: 2}}); ok {
		t.Error("a van-only mix must report ok=false")
	}
	if got, ok := largestMotoCapacity([]FleetSpec{
		{VehicleType: domain.VehicleMoto, MaxUnits: 15, Count: 4},
		{VehicleType: domain.VehicleMoto, MaxUnits: 25, Count: 2},
		{VehicleType: domain.VehicleVan, MaxUnits: 60, Count: 2},
	}); !ok || got != 25 {
		t.Errorf("largestMotoCapacity = %d, %v; want 25, true (the larger of the two moto specs)", got, ok)
	}
	if got, ok := largestMotoCapacity([]FleetSpec{
		{VehicleType: domain.VehicleMoto, MaxUnits: 0, Count: 4}, // unconstrained
	}); !ok || got < 1000 {
		t.Errorf("largestMotoCapacity with an unconstrained moto = %d, %v; want a large sentinel, true", got, ok)
	}
}
