package domain

import "math"

// EarthRadiusM is the mean Earth radius in meters.
const EarthRadiusM = 6371008.8

// Point is a WGS84 coordinate.
type Point struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}

// HaversineM returns the great-circle distance between a and b in meters.
func HaversineM(a, b Point) float64 {
	lat1 := a.Lat * math.Pi / 180
	lat2 := b.Lat * math.Pi / 180
	dLat := lat2 - lat1
	dLng := (b.Lng - a.Lng) * math.Pi / 180

	h := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1)*math.Cos(lat2)*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * EarthRadiusM * math.Asin(math.Sqrt(math.Min(1, h)))
}

// Interpolate returns the point at fraction t along the straight line a->b.
// t is clamped to [0,1]. Adequate for the short intra-city hops we simulate;
// a road-following provider supplies real geometry instead.
func Interpolate(a, b Point, t float64) Point {
	t = math.Max(0, math.Min(1, t))
	return Point{
		Lat: a.Lat + (b.Lat-a.Lat)*t,
		Lng: a.Lng + (b.Lng-a.Lng)*t,
	}
}

// Polyline is a path with precomputed cumulative distances, so a position along
// it can be found without re-measuring every segment on each simulation tick.
type Polyline struct {
	Points []Point
	// cum[i] is the distance from Points[0] to Points[i]; cum[0] is always 0.
	cum []float64
}

// NewPolyline measures a path once. A path of fewer than two points is padded by
// repeating the single point, so callers never have to special-case degenerate
// geometry.
func NewPolyline(pts []Point) Polyline {
	switch len(pts) {
	case 0:
		return Polyline{Points: nil, cum: nil}
	case 1:
		return Polyline{Points: []Point{pts[0], pts[0]}, cum: []float64{0, 0}}
	}
	cum := make([]float64, len(pts))
	for i := 1; i < len(pts); i++ {
		cum[i] = cum[i-1] + HaversineM(pts[i-1], pts[i])
	}
	return Polyline{Points: pts, cum: cum}
}

// LengthM is the total path length.
func (p Polyline) LengthM() float64 {
	if len(p.cum) == 0 {
		return 0
	}
	return p.cum[len(p.cum)-1]
}

// At returns the point at fraction t of the path length. t is clamped to [0,1].
//
// For a two-point path this is exactly Interpolate, which is what keeps the
// analytic provider's behaviour unchanged by the move to polylines.
func (p Polyline) At(t float64) Point {
	if len(p.Points) == 0 {
		return Point{}
	}
	if t <= 0 {
		return p.Points[0]
	}
	last := len(p.Points) - 1
	if t >= 1 {
		return p.Points[last]
	}
	total := p.LengthM()
	if total == 0 {
		return p.Points[0]
	}
	target := t * total

	// Walk to the segment containing target. Paths here are short (a road route
	// across Bursa is a few hundred points), so a linear scan is cheaper than
	// the bookkeeping a binary search would need.
	i := 1
	for i < last && p.cum[i] < target {
		i++
	}
	segStart, segEnd := p.cum[i-1], p.cum[i]
	segLen := segEnd - segStart
	if segLen <= 0 {
		return p.Points[i]
	}
	return Interpolate(p.Points[i-1], p.Points[i], (target-segStart)/segLen)
}

// Split divides the path at fraction t into the portion already travelled and
// the portion still ahead. Both slices include the split point, so each draws as
// a continuous line without a visible gap at the join.
//
// The split happens here rather than in the client because finding the point at
// t needs the cumulative segment lengths, and duplicating that arithmetic in a
// second language is how the two drift apart.
func (p Polyline) Split(t float64) (before, after []Point) {
	if len(p.Points) == 0 {
		return nil, nil
	}
	last := len(p.Points) - 1
	if t <= 0 {
		return []Point{p.Points[0]}, append([]Point(nil), p.Points...)
	}
	if t >= 1 {
		return append([]Point(nil), p.Points...), []Point{p.Points[last]}
	}

	at := p.At(t)
	total := p.LengthM()
	if total == 0 {
		return []Point{p.Points[0]}, append([]Point(nil), p.Points...)
	}
	target := t * total

	// i is the index of the first point at or beyond the split.
	i := 1
	for i < last && p.cum[i] < target {
		i++
	}
	before = append(before, p.Points[:i]...)
	before = append(before, at)
	after = append(after, at)
	after = append(after, p.Points[i:]...)
	return before, after
}
