package sim

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"marketpaket/internal/domain"
	"marketpaket/internal/routing"
)

// leg is a courier's in-progress movement between two points.
//
// The courier is advanced by interpolating along the leg so that it arrives
// exactly when the route provider said it would. With the analytic provider
// there is no independent ground truth, so any divergence between projected and
// realised travel would be a pure artefact of two different formulas rather than
// a real effect -- and it would show up in the metrics as if the model were
// wrong. Swapping in a road-network provider makes the divergence genuine, and
// then it is worth measuring.
type leg struct {
	path   domain.Polyline // the route actually followed, origin first
	to     domain.Point    // destination, kept for cheap identity checks
	depart time.Time
	dur    time.Duration
	distM  float64 // distance charged by the provider, not necessarily path length
	movedM float64 // distance already credited to the courier
}

func (l *leg) progress(now time.Time) float64 {
	if l.dur <= 0 {
		return 1
	}
	f := float64(now.Sub(l.depart)) / float64(l.dur)
	if f < 0 {
		return 0
	}
	if f > 1 {
		return 1
	}
	return f
}

func (l *leg) arrived(now time.Time) bool { return !now.Before(l.depart.Add(l.dur)) }

// advance moves the courier along the leg and credits the distance covered
// since the last tick.
func (l *leg) advance(c *domain.Courier, now time.Time) {
	f := l.progress(now)
	c.Loc = l.path.At(f)
	// Distance credited follows the provider's DistanceM, not the drawn path
	// length. For the analytic provider those differ -- the two-point path is a
	// chord while DistanceM carries the detour factor -- and the charged figure
	// is the one every metric and cost term is expressed in.
	target := l.distM * f
	if d := target - l.movedM; d > 0 {
		c.DistanceM += d
		l.movedM = target
	}
}

// startLeg builds a leg from the courier's current position to dst.
func startLeg(p routing.Provider, c *domain.Courier, dst domain.Point, now time.Time) (*leg, error) {
	r, err := p.Route(c.Loc, dst, now)
	if err != nil {
		return nil, err
	}
	geom := r.Geometry
	if len(geom) < 2 {
		// A provider is required to return both endpoints; fall back rather than
		// stranding the courier on a malformed response.
		geom = []domain.Point{c.Loc, dst}
	}
	return &leg{
		path:   domain.NewPolyline(geom),
		to:     dst,
		depart: now,
		dur:    r.Duration,
		distM:  r.DistanceM,
	}, nil
}

// SpawnCouriers creates n couriers spread across the branches, each starting at
// its home branch. Assigning them round-robin rather than randomly keeps the
// starting fleet identical for every policy on a given seed.
func SpawnCouriers(w *World, n int, shiftEnd time.Time, speedKmh float64) {
	branches := w.Branches()
	if len(branches) == 0 {
		panic("sim: cannot spawn couriers with no branches")
	}
	for i := 0; i < n; i++ {
		b := branches[i%len(branches)]
		w.AddCourier(domain.Courier{
			ID:           fmt.Sprintf("CR-%02d", i+1),
			Plate:        courierPlate(i),
			Loc:          b.Loc,
			State:        domain.CourierIdle,
			HomeBranchID: b.ID,
			ShiftEnd:     shiftEnd,
			SpeedKmh:     speedKmh,
		})
	}
}

// FleetSpec is one homogeneous slice of a heterogeneous fleet: Count couriers
// of one VehicleType, all sharing the same speed and capacity.
type FleetSpec struct {
	VehicleType domain.VehicleType
	SpeedKmh    float64
	MaxUnits    int     // 0 = unconstrained, same convention as domain.Courier.MaxUnits
	MaxRangeM   float64 // 0 = unconstrained, same convention as domain.Courier.MaxRangeM
	Count       int
}

// SpawnFleet generalises SpawnCouriers to a heterogeneous mix (see FleetSpec),
// opt-in via Config.FleetMix. Branch assignment follows the same round-robin
// index SpawnCouriers uses, across the whole mix in the order given --
// deterministic, no new random stream needed since the composition is an
// explicit list rather than drawn.
func SpawnFleet(w *World, mix []FleetSpec, shiftEnd time.Time) {
	branches := w.Branches()
	if len(branches) == 0 {
		panic("sim: cannot spawn couriers with no branches")
	}
	i := 0
	for _, spec := range mix {
		for k := 0; k < spec.Count; k++ {
			b := branches[i%len(branches)]
			w.AddCourier(domain.Courier{
				ID:           fmt.Sprintf("CR-%02d", i+1),
				Plate:        courierPlate(i),
				Loc:          b.Loc,
				State:        domain.CourierIdle,
				HomeBranchID: b.ID,
				ShiftEnd:     shiftEnd,
				SpeedKmh:     spec.SpeedKmh,
				VehicleType:  spec.VehicleType,
				MaxUnits:     spec.MaxUnits,
				MaxRangeM:    spec.MaxRangeM,
			})
			i++
		}
	}
}

// ParseFleetMix parses a "-fleet-mix"-style spec: comma-separated entries of
// the form "vehicleType:count:maxUnits[:maxRangeKm]" (maxUnits=0 for
// unconstrained capacity; maxRangeKm omitted or 0 for unconstrained range --
// a HARD eligibility cutoff, see domain.Courier.MaxRangeM's doc for why this
// is not a cost weight). Every spec shares speedKmh -- the plan's own
// "reject different SpeedKmh per vehicle type" call: speed is a separate,
// uncalibrated axis this feature deliberately does not touch.
//
// Shared by cmd/sim's -fleet-mix flag and cmd/api's live reset endpoint, so
// the two never drift into accepting different formats for the same string.
func ParseFleetMix(spec string, speedKmh float64) ([]FleetSpec, error) {
	var out []FleetSpec
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		fields := strings.Split(part, ":")
		if len(fields) != 3 && len(fields) != 4 {
			return nil, fmt.Errorf("fleet-mix: %q must be vehicleType:count:maxUnits[:maxRangeKm]", part)
		}
		count, err := strconv.Atoi(fields[1])
		if err != nil || count <= 0 {
			return nil, fmt.Errorf("fleet-mix: %q has an invalid count", part)
		}
		maxUnits, err := strconv.Atoi(fields[2])
		if err != nil || maxUnits < 0 {
			return nil, fmt.Errorf("fleet-mix: %q has an invalid maxUnits", part)
		}
		var maxRangeM float64
		if len(fields) == 4 {
			maxRangeKm, err := strconv.ParseFloat(fields[3], 64)
			if err != nil || maxRangeKm < 0 {
				return nil, fmt.Errorf("fleet-mix: %q has an invalid maxRangeKm", part)
			}
			maxRangeM = maxRangeKm * 1000
		}
		out = append(out, FleetSpec{
			VehicleType: domain.VehicleType(fields[0]),
			SpeedKmh:    speedKmh,
			MaxUnits:    maxUnits,
			MaxRangeM:   maxRangeM,
			Count:       count,
		})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("fleet-mix: %q produced no fleet entries", spec)
	}
	return out, nil
}

// courierPlateLetterGroups cycles through a fixed set of three-letter groups
// for courierPlate. Not exhaustive -- just enough that a fleet of a few dozen
// couriers doesn't all carry the same three letters.
var courierPlateLetterGroups = []string{
	"ABC", "BCD", "DEF", "EFG", "FGH", "GHK", "HKL", "KLM", "LMN", "MNP",
}

// courierPlate returns a deterministic, Bursa-registered-looking plate (16 is
// Bursa's real province code) for spawn index i.
//
// Deterministic, not random, on purpose: two runs of the same seed must spawn
// an identical fleet, and a courier's plate is part of that fleet's identity
// the same way its id is -- drawing it from math/rand would make it depend on
// draw order relative to demand/stock generation, one more thing that could
// silently drift between a measurement run and a live dashboard reset.
func courierPlate(i int) string {
	group := courierPlateLetterGroups[i%len(courierPlateLetterGroups)]
	return fmt.Sprintf("16 %s %03d", group, 100+i)
}
