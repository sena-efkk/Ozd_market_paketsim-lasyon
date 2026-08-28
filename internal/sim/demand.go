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

// Slot is one fixed daily delivery window, expressed as an offset from local
// midnight. This is deliberately NOT a general VRPTW time window: real slot
// times repeat identically every day, so a small fixed list is the whole
// model -- no per-order window, no advance-planning epoch.
type Slot struct {
	Start time.Duration
	End   time.Duration
}

// DefaultSlots is the company's actual daily delivery schedule: 10:00-12:30,
// 13:00-15:30, 16:00-18:30, 19:00-22:00.
func DefaultSlots() []Slot {
	h, m := time.Hour, time.Minute
	return []Slot{
		{Start: 10 * h, End: 12*h + 30*m},
		{Start: 13 * h, End: 15*h + 30*m},
		{Start: 16 * h, End: 18*h + 30*m},
		{Start: 19 * h, End: 22 * h},
	}
}

// nextSlotEnd rounds an order's promise deadline up to the end of the next
// fixed delivery window it still qualifies to join -- the window it falls
// inside, or (if placed in the gap between two windows) the next one to
// start. Falls back to a plain PromiseWindow offset when slots is empty, so
// the feature is opt-in and every existing measured finding is unaffected.
//
// slots is assumed sorted by Start and non-overlapping, the same list
// repeating every day. If now falls after the last window of the day has
// already ended, the order rolls to the first window of the FOLLOWING day --
// a real order can never be promised a window that has already closed.
func nextSlotEnd(now time.Time, promiseWindow time.Duration, slots []Slot) time.Time {
	if len(slots) == 0 {
		return now.Add(promiseWindow)
	}
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	since := now.Sub(midnight)
	for _, s := range slots {
		if since < s.End {
			return midnight.Add(s.End)
		}
	}
	return midnight.AddDate(0, 0, 1).Add(slots[0].End)
}

// Demand generates synthetic orders. All randomness that affects WHAT is
// ordered and WHEN comes from the injected *rand.Rand, so a seed fully
// determines the order stream and two policies can be compared on identical
// input.
type Demand struct {
	zones []store.DemandZone
	skus  []store.SKU
	rnd   *rand.Rand

	// flavor draws the courier-panel-only decorative fields (delivery note,
	// address detail, payment method) from a stream INDEPENDENT of rnd. These
	// fields feed no cost term and no dispatch decision, but consuming draws
	// from the same stream as Dest/Lines/PromiseBy would still shift every
	// order after the first one that uses it, perturbing the exact order
	// stream every measured finding in this project is computed against, for
	// a purely cosmetic reason. A nil flavor (the zero value) is valid: the
	// flavour fields are simply left blank, which is why every call site below
	// checks for it rather than assuming callers always provide one.
	flavor *rand.Rand

	// BaseOrdersPerHour is the arrival rate at profile 1.0.
	BaseOrdersPerHour float64
	Profile           DemandProfile

	// PromiseWindow is the SLA offered at order time.
	PromiseWindow time.Duration

	// Slots are the company's fixed daily delivery windows (see DefaultSlots).
	// Nil (the zero value, and what NewDemand always sets) is off: PromiseBy
	// falls back to the plain now+PromiseWindow offset, which is the behaviour
	// every existing measured finding in this project was computed against.
	// When set, PromiseBy is rounded up to the end of the next window instead
	// -- see nextSlotEnd.
	Slots []Slot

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

// SetFlavor wires the independent random stream for the courier-panel-only
// decorative fields (delivery note, address detail, payment method) -- see the
// flavor field's doc for why it must be a separate stream from rnd. Optional:
// skip this call and every order simply carries none of those fields, which is
// exactly what cmd/sim's measurement runs do, since nothing there reads them.
func (d *Demand) SetFlavor(rnd *rand.Rand) { d.flavor = rnd }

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
	lines, totalTRY := d.sampleBasket()
	o := domain.Order{
		ID:        fmt.Sprintf("ORD-%05d", d.seq),
		Dest:      dest,
		Lines:     lines,
		Status:    domain.OrderPending,
		PlacedAt:  now,
		PromiseBy: nextSlotEnd(now, d.PromiseWindow, d.Slots),
	}
	d.applyFlavor(&o, totalTRY)
	return o
}

// deliveryNotes is a fixed pool of courier instructions. About half of orders
// carry none, which is roughly how often a real customer actually leaves one.
var deliveryNotes = []string{
	"Zili çalmayın, bebek uyuyor.",
	"Kapıya bırakın, temassız teslimat.",
	"Güvenliğe/resepsiyona bırakabilirsiniz.",
	"Geldiğinizde arayın lütfen.",
	"Asansör arızalı, lütfen merdivenden çıkın.",
	"Kapıcıya teslim edilebilir.",
}

// doorbellSurnames stands in for the "Zil: ___" name on a synthetic address
// brief -- see AddressDetail's doc: this has no connection to any real person.
var doorbellSurnames = []string{
	"Yılmaz", "Kaya", "Demir", "Şahin", "Çelik",
	"Yıldız", "Aydın", "Öztürk", "Arslan", "Doğan",
}

// applyFlavor fills Order's courier-panel-only decorative fields from the
// independent flavor stream. A nil flavor (see the field's doc) leaves them
// all blank -- exactly cmd/sim's measurement runs, which never wire one up
// because nothing there reads these fields.
func (d *Demand) applyFlavor(o *domain.Order, totalTRY float64) {
	if d.flavor == nil {
		return
	}
	o.TotalTRY = totalTRY

	if d.flavor.Float64() < 0.45 {
		o.DeliveryNote = deliveryNotes[d.flavor.Intn(len(deliveryNotes))]
	}

	floor := 1 + d.flavor.Intn(8)
	apt := 1 + d.flavor.Intn(16)
	name := doorbellSurnames[d.flavor.Intn(len(doorbellSurnames))]
	if d.flavor.Float64() < 0.35 {
		code := 1000 + d.flavor.Intn(9000)
		o.AddressDetail = fmt.Sprintf("Kat %d, Daire %d, Zil: %s · Site giriş kodu: %d#", floor, apt, name, code)
	} else {
		o.AddressDetail = fmt.Sprintf("Kat %d, Daire %d, Zil: %s", floor, apt, name)
	}

	switch r := d.flavor.Float64(); {
	case r < 0.70:
		o.PaymentMethod = domain.PaymentOnlinePaid
	case r < 0.85:
		o.PaymentMethod = domain.PaymentCODCard
	default:
		o.PaymentMethod = domain.PaymentCODCash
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
// The returned total is priced from data/skus.json's synthetic priceTry field
// (see that file's _priceNote) -- shown on the courier panel's payment card,
// never read by the cost model.
func (d *Demand) sampleBasket() ([]domain.OrderLine, float64) {
	lines := int(math.Round(math.Exp(2.15 + 0.62*d.rnd.NormFloat64())))
	if lines < 1 {
		lines = 1
	}
	if lines > len(d.skus) {
		lines = len(d.skus)
	}

	picked := make(map[int]bool, lines)
	out := make([]domain.OrderLine, 0, lines)
	var totalTRY float64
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
		totalTRY += float64(qty) * d.skus[i].PriceTRY
	}
	return out, totalTRY
}
