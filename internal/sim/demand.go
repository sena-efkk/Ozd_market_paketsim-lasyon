package sim

import (
	"fmt"
	"math"
	"math/rand"
	"time"

	"marketpaket/internal/domain"
	"marketpaket/internal/store"
)

// DemandProfile scales the base arrival rate by hour of day.
//
// Grocery delivery demand is not flat: it bumps at lunch and peaks sharply after
// work. This matters because the evening peak coincides with the traffic peak and
// with picker saturation -- the three compound, and a flat arrival rate hides the
// exact window where dispatch policy matters most.
//
// Hand-tuned assumption, not measured demand.
type DemandProfile [24]float64

func DefaultDemandProfile() DemandProfile {
	return DemandProfile{
		//00    01    02    03    04    05    06    07    08    09    10    11
		0.05, 0.03, 0.02, 0.02, 0.03, 0.05, 0.12, 0.25, 0.45, 0.65, 0.85, 1.10,
		//12    13    14    15    16    17    18    19    20    21    22    23
		1.30, 1.20, 0.90, 0.85, 1.00, 1.40, 1.80, 1.90, 1.60, 1.10, 0.50, 0.20,
	}
}

func (p DemandProfile) At(t time.Time) float64 { return p[t.Hour()] }

// Demand generates synthetic orders. All randomness comes from the injected
// *rand.Rand, so a seed fully determines the order stream and two policies can
// be compared on identical input.
type Demand struct {
	zones []store.DemandZone
	skus  []store.SKU
	rnd   *rand.Rand

	// BaseOrdersPerHour is the arrival rate at profile 1.0.
	BaseOrdersPerHour float64
	Profile           DemandProfile

	// PromiseWindow is the SLA offered at order time.
	PromiseWindow time.Duration

	zoneCum []float64 // cumulative zone weights
	skuCum  []float64 // cumulative sku popularity
	seq     int
}

// NewDemand builds a generator over the seed's zones and catalogue.
func NewDemand(s *store.Seed, rnd *rand.Rand, baseOrdersPerHour float64, promise time.Duration) *Demand {
	d := &Demand{
		zones:             s.Zones,
		skus:              s.SKUs,
		rnd:               rnd,
		BaseOrdersPerHour: baseOrdersPerHour,
		Profile:           DefaultDemandProfile(),
		PromiseWindow:     promise,
	}
	var acc float64
	for _, z := range s.Zones {
		acc += z.Weight
		d.zoneCum = append(d.zoneCum, acc)
	}
	acc = 0
	for _, k := range s.SKUs {
		acc += k.Popularity
		d.skuCum = append(d.skuCum, acc)
	}
	return d
}

// NextInterval returns the wait until the next arrival, drawn from an exponential
// distribution at the rate applicable at now (a Poisson process).
func (d *Demand) NextInterval(now time.Time) time.Duration {
	rate := d.BaseOrdersPerHour * d.Profile.At(now)
	if rate <= 0 {
		return time.Hour // effectively closed
	}
	// Inverse-transform sampling of Exp(rate).
	u := d.rnd.Float64()
	for u == 0 {
		u = d.rnd.Float64()
	}
	hours := -math.Log(u) / rate
	return time.Duration(hours * float64(time.Hour))
}

// Order builds one synthetic order placed at now, at a destination drawn from
// the seed's demand zones.
func (d *Demand) Order(now time.Time) domain.Order {
	return d.OrderAt(now, d.sampleDest())
}

// OrderAt builds a synthetic order at an explicit destination -- e.g. a point a
// dashboard user clicked on the map -- while still drawing a realistic basket
// from the same distribution as generated demand. It shares the same sequence
// counter as Order, so IDs never collide between generated and injected orders.
func (d *Demand) OrderAt(now time.Time, dest domain.Point) domain.Order {
	d.seq++
	return domain.Order{
		ID:        fmt.Sprintf("ORD-%05d", d.seq),
		Dest:      dest,
		Lines:     d.sampleBasket(),
		Status:    domain.OrderPending,
		PlacedAt:  now,
		PromiseBy: now.Add(d.PromiseWindow),
	}
}

// sampleDest picks a zone by weight, then a point uniformly inside its disk.
func (d *Demand) sampleDest() domain.Point {
	total := d.zoneCum[len(d.zoneCum)-1]
	x := d.rnd.Float64() * total
	i := 0
	for i < len(d.zoneCum)-1 && x > d.zoneCum[i] {
		i++
	}
	z := d.zones[i]

	// sqrt(u) gives uniform density over area rather than clustering at the centre.
	r := z.RadiusM * math.Sqrt(d.rnd.Float64())
	theta := d.rnd.Float64() * 2 * math.Pi
	dLat := (r * math.Sin(theta)) / 111320.0
	dLng := (r * math.Cos(theta)) / (111320.0 * math.Cos(z.Center.Lat*math.Pi/180))
	return domain.Point{Lat: z.Center.Lat + dLat, Lng: z.Center.Lng + dLng}
}

// sampleBasket draws distinct SKUs by popularity, with a lognormal line count.
func (d *Demand) sampleBasket() []domain.OrderLine {
	lines := int(math.Round(math.Exp(2.15 + 0.62*d.rnd.NormFloat64())))
	if lines < 1 {
		lines = 1
	}
	if lines > len(d.skus) {
		lines = len(d.skus)
	}

	picked := make(map[int]bool, lines)
	out := make([]domain.OrderLine, 0, lines)
	total := d.skuCum[len(d.skuCum)-1]
	for len(out) < lines {
		x := d.rnd.Float64() * total
		i := 0
		for i < len(d.skuCum)-1 && x > d.skuCum[i] {
			i++
		}
		if picked[i] {
			continue // already in the basket, redraw
		}
		picked[i] = true
		// Most lines are a single unit; a few are bulk.
		qty := 1
		if d.rnd.Float64() < 0.28 {
			qty = 2 + d.rnd.Intn(3)
		}
		out = append(out, domain.OrderLine{
			SKU:      d.skus[i].SKU,
			Qty:      qty,
			Category: d.skus[i].Category,
		})
	}
	return out
}
