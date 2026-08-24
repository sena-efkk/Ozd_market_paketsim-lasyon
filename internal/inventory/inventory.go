// Package inventory answers "can this branch supply this basket".
package inventory

import (
	"fmt"
	"math/rand"
	"sort"

	"marketpaket/internal/store"
)

// Provider reports stock availability per branch.
//
// Missing returns the SKUs the branch cannot supply. An empty result means the
// branch can fulfil the whole basket. Returning the missing SKUs rather than a
// bool is deliberate: the same call feeds both the hard-constraint check and the
// human-readable elimination reason.
//
// Swapping the synthetic implementation for a real ERP adapter requires no
// change above this interface.
type Provider interface {
	Missing(branchID string, skus []string) []string
	Name(sku string) string
	Price(sku string) float64
}

// Memory is a synthetic, deterministic stock table.
type Memory struct {
	// carried[branchID][sku] is true when the branch stocks the SKU.
	carried map[string]map[string]bool
	names   map[string]string
	prices  map[string]float64
}

// NewSynthetic builds an assortment table from the seed. Each branch
// independently omits a SKU with that SKU's assortmentGap, drawn from rnd, so the
// same seed always yields the same table.
func NewSynthetic(s *store.Seed, rnd *rand.Rand) *Memory {
	m := &Memory{
		carried: make(map[string]map[string]bool, len(s.Branches)),
		names:   make(map[string]string, len(s.SKUs)),
		prices:  make(map[string]float64, len(s.SKUs)),
	}
	for _, k := range s.SKUs {
		m.names[k.SKU] = k.Name
		m.prices[k.SKU] = k.PriceTRY
	}
	// Iterate branches and SKUs in a fixed order so the draw sequence -- and
	// therefore the table -- is reproducible.
	for _, b := range s.Branches {
		row := make(map[string]bool, len(s.SKUs))
		for _, k := range s.SKUs {
			row[k.SKU] = rnd.Float64() >= k.AssortmentGap
		}
		m.carried[b.ID] = row
	}
	return m
}

func (m *Memory) Missing(branchID string, skus []string) []string {
	row, ok := m.carried[branchID]
	if !ok {
		return skus // unknown branch supplies nothing
	}
	var missing []string
	for _, s := range skus {
		if !row[s] {
			missing = append(missing, s)
		}
	}
	return missing
}

func (m *Memory) Name(sku string) string {
	if n, ok := m.names[sku]; ok {
		return n
	}
	return sku
}

func (m *Memory) Price(sku string) float64 {
	return m.prices[sku]
}

// Set overrides one cell. Used by tests and by the dashboard's "mark out of
// stock" control.
func (m *Memory) Set(branchID, sku string, inStock bool) {
	if row, ok := m.carried[branchID]; ok {
		row[sku] = inStock
	}
}

// Coverage reports the fraction of catalogue SKUs each branch stocks, sorted by
// branch id. Used to sanity-check a generated table.
func (m *Memory) Coverage() []string {
	ids := make([]string, 0, len(m.carried))
	for id := range m.carried {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		row := m.carried[id]
		n := 0
		for _, ok := range row {
			if ok {
				n++
			}
		}
		out = append(out, fmt.Sprintf("%s %d/%d", id, n, len(row)))
	}
	return out
}
