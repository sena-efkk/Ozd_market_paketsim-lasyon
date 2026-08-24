// Package store loads seed data and holds operational state.
package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"marketpaket/internal/domain"
)

// SKU is a catalogue entry.
type SKU struct {
	SKU        string          `json:"sku"`
	Name       string          `json:"name"`
	Category   domain.Category `json:"category"`
	Popularity float64         `json:"popularity"`
	// AssortmentGap is the chance a branch does not carry the SKU at all. It is
	// deliberately small: whether a hypermarket lists an item is a different
	// question from whether it is on the shelf right now, and conflating them puts
	// a hard ceiling on service rate that no fleet size can lift.
	AssortmentGap float64 `json:"assortmentGap"`
	// PriceTRY is a plausible retail price, used only to show a basket total on
	// the courier panel's payment card. Not a real Özdilek price list.
	PriceTRY float64 `json:"priceTry"`
}

// DemandZone is a weighted area from which synthetic customer locations are
// sampled. No real customer data is ever stored here.
type DemandZone struct {
	ID      string       `json:"id"`
	Name    string       `json:"name"`
	Center  domain.Point `json:"center"`
	RadiusM float64      `json:"radiusM"`
	Weight  float64      `json:"weight"`
}

// Seed is the full static input set.
type Seed struct {
	Branches []domain.Branch
	SKUs     []SKU
	Zones    []DemandZone

	// PlaceholderBranches lists branches still carrying approximate
	// coordinates. Callers surface this so no result is reported as if the
	// geography were surveyed.
	PlaceholderBranches []string
}

type branchFile struct {
	Branches []struct {
		ID              string       `json:"id"`
		Name            string       `json:"name"`
		Placeholder     bool         `json:"placeholder"`
		Loc             domain.Point `json:"loc"`
		ServiceRadiusM  float64      `json:"serviceRadiusM"`
		Pickers         int          `json:"pickers"`
		BasePrepMinutes float64      `json:"basePrepMinutes"`
		ColdCapability  string       `json:"coldCapability"`
		OpenFromHour    int          `json:"openFromHour"`
		OpenToHour      int          `json:"openToHour"`
	} `json:"branches"`
}

// LoadSeed reads branches.json, skus.json and demand_zones.json from dir and
// validates them. It fails loudly: bad seed data silently corrupts every
// downstream metric, so it must never be tolerated.
func LoadSeed(dir string) (*Seed, error) {
	var bf branchFile
	if err := readJSON(filepath.Join(dir, "branches.json"), &bf); err != nil {
		return nil, err
	}
	var sf struct {
		SKUs []SKU `json:"skus"`
	}
	if err := readJSON(filepath.Join(dir, "skus.json"), &sf); err != nil {
		return nil, err
	}
	var zf struct {
		Zones []DemandZone `json:"zones"`
	}
	if err := readJSON(filepath.Join(dir, "demand_zones.json"), &zf); err != nil {
		return nil, err
	}

	s := &Seed{SKUs: sf.SKUs, Zones: zf.Zones}
	seenBranch := map[string]bool{}
	for i, b := range bf.Branches {
		switch {
		case b.ID == "":
			return nil, fmt.Errorf("branches[%d]: empty id", i)
		case seenBranch[b.ID]:
			return nil, fmt.Errorf("branches[%d]: duplicate id %q", i, b.ID)
		case b.Pickers <= 0:
			return nil, fmt.Errorf("branch %s: pickers must be > 0, got %d", b.ID, b.Pickers)
		case b.ServiceRadiusM <= 0:
			return nil, fmt.Errorf("branch %s: serviceRadiusM must be > 0", b.ID)
		case b.BasePrepMinutes <= 0 || b.BasePrepMinutes > 60:
			return nil, fmt.Errorf("branch %s: basePrepMinutes must be in (0,60], got %g", b.ID, b.BasePrepMinutes)
		case b.OpenToHour <= b.OpenFromHour:
			return nil, fmt.Errorf("branch %s: openToHour must exceed openFromHour", b.ID)
		case b.ColdCapability == "":
			return nil, fmt.Errorf("branch %s: coldCapability is required (none|chilled|frozen)", b.ID)
		case b.Loc.Lat == 0 || b.Loc.Lng == 0:
			return nil, fmt.Errorf("branch %s: missing coordinates", b.ID)
		}
		cold, ok := domain.ColdTierFromString(b.ColdCapability)
		if !ok {
			return nil, fmt.Errorf("branch %s: unknown coldCapability %q (want none|chilled|frozen)",
				b.ID, b.ColdCapability)
		}
		seenBranch[b.ID] = true
		if b.Placeholder {
			s.PlaceholderBranches = append(s.PlaceholderBranches, b.ID)
		}
		s.Branches = append(s.Branches, domain.Branch{
			ID:             b.ID,
			Name:           b.Name,
			Loc:            b.Loc,
			ServiceRadiusM: b.ServiceRadiusM,
			Pickers:        b.Pickers,
			BasePrepTime:   time.Duration(b.BasePrepMinutes * float64(time.Minute)),
			ColdCapability: cold,
			OpenFrom:       time.Duration(b.OpenFromHour) * time.Hour,
			OpenTo:         time.Duration(b.OpenToHour) * time.Hour,
		})
	}
	if len(s.Branches) == 0 {
		return nil, fmt.Errorf("no branches loaded")
	}

	seenSKU := map[string]bool{}
	var pop float64
	for i, k := range s.SKUs {
		switch {
		case k.SKU == "":
			return nil, fmt.Errorf("skus[%d]: empty sku", i)
		case seenSKU[k.SKU]:
			return nil, fmt.Errorf("skus[%d]: duplicate sku %q", i, k.SKU)
		case k.Popularity <= 0:
			return nil, fmt.Errorf("sku %s: popularity must be > 0", k.SKU)
		case k.AssortmentGap < 0 || k.AssortmentGap >= 1:
			return nil, fmt.Errorf("sku %s: assortmentGap must be in [0,1)", k.SKU)
		case k.Category != domain.CatAmbient && k.Category != domain.CatChilled && k.Category != domain.CatFrozen:
			return nil, fmt.Errorf("sku %s: unknown category %q", k.SKU, k.Category)
		}
		seenSKU[k.SKU] = true
		pop += k.Popularity
	}
	if pop == 0 {
		return nil, fmt.Errorf("no skus loaded")
	}

	var wsum float64
	for i, z := range s.Zones {
		if z.Weight <= 0 {
			return nil, fmt.Errorf("zones[%d] %s: weight must be > 0", i, z.ID)
		}
		if z.RadiusM <= 0 {
			return nil, fmt.Errorf("zones[%d] %s: radiusM must be > 0", i, z.ID)
		}
		wsum += z.Weight
	}
	if wsum == 0 {
		return nil, fmt.Errorf("no demand zones loaded")
	}
	return s, nil
}

func readJSON(path string, dst any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("open seed file: %w", err)
	}
	// Seed files carry "_"-prefixed documentation keys (warnings, notes). Strip
	// them so strict decoding can still catch a real typo like "picker".
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return fmt.Errorf("decode %s: %w", filepath.Base(path), err)
	}
	for k := range top {
		if strings.HasPrefix(k, "_") {
			delete(top, k)
		}
	}
	stripped, err := json.Marshal(top)
	if err != nil {
		return fmt.Errorf("re-encode %s: %w", filepath.Base(path), err)
	}
	dec := json.NewDecoder(bytes.NewReader(stripped))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("decode %s: %w", filepath.Base(path), err)
	}
	return nil
}
