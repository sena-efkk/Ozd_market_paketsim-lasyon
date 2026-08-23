package store

import (
	"os"
	"path/filepath"
	"testing"

	"marketpaket/internal/domain"
)

const dataDir = "../../data"

func TestLoadSeed(t *testing.T) {
	s, err := LoadSeed(dataDir)
	if err != nil {
		t.Fatalf("LoadSeed: %v", err)
	}
	if len(s.Branches) < 3 {
		t.Fatalf("want >=3 branches, got %d", len(s.Branches))
	}
	if len(s.SKUs) < 10 {
		t.Fatalf("want >=10 skus, got %d", len(s.SKUs))
	}
	if len(s.Zones) < 3 {
		t.Fatalf("want >=3 zones, got %d", len(s.Zones))
	}
	t.Logf("%d/%d branches still carry placeholder coordinates", len(s.PlaceholderBranches), len(s.Branches))
}

// TestBranchServiceAreasOverlap pins a design requirement, not an accident.
// If every branch served a disjoint area, branch selection would be forced and
// the optimizer would have nothing to compare. At least one destination must be
// reachable from two or more branches.
func TestBranchServiceAreasOverlap(t *testing.T) {
	s, err := LoadSeed(dataDir)
	if err != nil {
		t.Fatalf("LoadSeed: %v", err)
	}
	pairs := 0
	for i := range s.Branches {
		for j := i + 1; j < len(s.Branches); j++ {
			a, b := s.Branches[i], s.Branches[j]
			d := domain.HaversineM(a.Loc, b.Loc)
			if d < a.ServiceRadiusM+b.ServiceRadiusM {
				pairs++
				t.Logf("overlap: %-24s <-> %-24s gap=%5.0fm radii=%.0f+%.0f",
					a.Name, b.Name, d, a.ServiceRadiusM, b.ServiceRadiusM)
			}
		}
	}
	if pairs == 0 {
		t.Fatal("no overlapping service areas: branch selection is trivial, the optimizer has nothing to decide")
	}
}

// TestEveryDemandZoneIsServable guards against zones no branch can reach, which
// would show up as unexplained dropped orders in the metrics.
func TestEveryDemandZoneIsServable(t *testing.T) {
	s, err := LoadSeed(dataDir)
	if err != nil {
		t.Fatalf("LoadSeed: %v", err)
	}
	for _, z := range s.Zones {
		n := 0
		for _, b := range s.Branches {
			if domain.HaversineM(b.Loc, z.Center) <= b.ServiceRadiusM {
				n++
			}
		}
		if n == 0 {
			t.Errorf("zone %s (%s) is outside every branch service radius", z.ID, z.Name)
			continue
		}
		t.Logf("zone %-14s servable by %d branch(es)", z.ID, n)
	}
}

// TestNoBranchIsStranded catches the failure the two tests above both missed: a
// branch that cannot reach any demand zone at all.
//
// Zone-to-branch coverage and branch-to-branch overlap can both look perfectly
// healthy while several branches sit outside all demand. That happened for real
// here -- when the real branch coordinates replaced the placeholders, four of
// seven branches went stranded and BR-01 quietly won almost every order. The
// suite stayed green throughout, because nothing asserted from the branch's side.
func TestNoBranchIsStranded(t *testing.T) {
	s, err := LoadSeed(dataDir)
	if err != nil {
		t.Fatalf("LoadSeed: %v", err)
	}
	for _, b := range s.Branches {
		var reach []string
		for _, z := range s.Zones {
			if domain.HaversineM(b.Loc, z.Center) <= b.ServiceRadiusM {
				reach = append(reach, z.ID)
			}
		}
		if len(reach) == 0 {
			t.Errorf("branch %s (%s) cannot reach any demand zone: it can never win an order, "+
				"so the geography gives the optimizer less choice than the branch count suggests",
				b.ID, b.Name)
			continue
		}
		t.Logf("branch %-6s reaches %d zone(s): %v", b.ID, len(reach), reach)
	}
}

// TestMostDemandHasBranchChoice pins the condition that makes branch selection a
// real decision rather than a lookup: most order volume must be reachable from
// more than one branch. With single-branch coverage the optimizer has nothing to
// weigh, and any "which branch and why" result is vacuous.
func TestMostDemandHasBranchChoice(t *testing.T) {
	s, err := LoadSeed(dataDir)
	if err != nil {
		t.Fatalf("LoadSeed: %v", err)
	}
	var total, contested float64
	for _, z := range s.Zones {
		n := 0
		for _, b := range s.Branches {
			if domain.HaversineM(b.Loc, z.Center) <= b.ServiceRadiusM {
				n++
			}
		}
		total += z.Weight
		if n >= 2 {
			contested += z.Weight
		} else {
			t.Logf("zone %-14s (weight %.0f) has only %d branch: no choice to make", z.ID, z.Weight, n)
		}
	}
	share := contested / total
	t.Logf("%.0f%% of demand weight is reachable from 2+ branches", share*100)
	if share < 0.80 {
		t.Errorf("only %.0f%% of demand has a branch choice; branch selection is mostly forced", share*100)
	}
}

func TestStrictDecodeRejectsTypo(t *testing.T) {
	dir := t.TempDir()
	copyFile(t, filepath.Join(dataDir, "skus.json"), filepath.Join(dir, "skus.json"))
	copyFile(t, filepath.Join(dataDir, "demand_zones.json"), filepath.Join(dir, "demand_zones.json"))
	// "picker" instead of "pickers" must be an error, not a silent zero.
	os.WriteFile(filepath.Join(dir, "branches.json"), []byte(`{
	  "_note": "doc keys must still be tolerated",
	  "branches": [{"id":"X","name":"X","loc":{"lat":40.2,"lng":29.0},
	    "serviceRadiusM":5000,"picker":3,"openFromHour":9,"openToHour":21}]}`), 0o644)

	if _, err := LoadSeed(dir); err == nil {
		t.Fatal("want error for misspelled field, got nil")
	} else {
		t.Logf("correctly rejected: %v", err)
	}
}

func TestValidationRejectsZeroPickers(t *testing.T) {
	dir := t.TempDir()
	copyFile(t, filepath.Join(dataDir, "skus.json"), filepath.Join(dir, "skus.json"))
	copyFile(t, filepath.Join(dataDir, "demand_zones.json"), filepath.Join(dir, "demand_zones.json"))
	os.WriteFile(filepath.Join(dir, "branches.json"), []byte(`{
	  "branches": [{"id":"X","name":"X","loc":{"lat":40.2,"lng":29.0},
	    "serviceRadiusM":5000,"pickers":0,"openFromHour":9,"openToHour":21}]}`), 0o644)

	if _, err := LoadSeed(dir); err == nil {
		t.Fatal("want error for zero pickers, got nil")
	}
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		t.Fatal(err)
	}
}
