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
