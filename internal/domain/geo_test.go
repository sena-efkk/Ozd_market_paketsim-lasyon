package domain

import (
	"math"
	"testing"
)

var (
	nilufer   = Point{Lat: 40.2130, Lng: 28.9950}
	osmangazi = Point{Lat: 40.1950, Lng: 29.0450}
)

// TestPolylineTwoPointsMatchesInterpolate is the compatibility guarantee behind
// the move from straight-line movement to polyline movement: with the two-point
// geometry the analytic provider returns, the new path must place the courier
// exactly where the old code did. Without this the switch would silently shift
// every measured result.
func TestPolylineTwoPointsMatchesInterpolate(t *testing.T) {
	p := NewPolyline([]Point{nilufer, osmangazi})
	for _, tt := range []float64{0, 0.01, 0.25, 0.5, 0.75, 0.99, 1} {
		got := p.At(tt)
		want := Interpolate(nilufer, osmangazi, tt)
		if math.Abs(got.Lat-want.Lat) > 1e-9 || math.Abs(got.Lng-want.Lng) > 1e-9 {
			t.Errorf("t=%.2f: polyline gave %+v, Interpolate gave %+v", tt, got, want)
		}
	}
}

// TestPolylineFollowsBendsRatherThanChord is the whole point of the type: a
// dog-leg route must place the midpoint on the road, not on the straight line
// between the endpoints.
func TestPolylineFollowsBendsRatherThanChord(t *testing.T) {
	// An L shape: north, then east. Equal-length legs.
	a := Point{Lat: 40.20, Lng: 29.00}
	b := Point{Lat: 40.25, Lng: 29.00}
	c := Point{Lat: 40.25, Lng: 29.07}
	p := NewPolyline([]Point{a, b, c})

	mid := p.At(0.5)
	chord := Interpolate(a, c, 0.5)
	t.Logf("polyline midpoint %+v vs straight-line midpoint %+v", mid, chord)

	// Halfway along an L lands near the corner, well off the chord.
	if HaversineM(mid, chord) < 1000 {
		t.Errorf("polyline midpoint is only %.0fm from the chord midpoint; "+
			"it is not following the bend", HaversineM(mid, chord))
	}
	// The two legs are near-equal, so the halfway point should sit close to the
	// corner b.
	if d := HaversineM(mid, b); d > 900 {
		t.Errorf("halfway point is %.0fm from the corner, expected to be near it", d)
	}
}

func TestPolylineLengthSumsSegments(t *testing.T) {
	a := Point{Lat: 40.20, Lng: 29.00}
	b := Point{Lat: 40.25, Lng: 29.00}
	c := Point{Lat: 40.25, Lng: 29.07}
	p := NewPolyline([]Point{a, b, c})

	want := HaversineM(a, b) + HaversineM(b, c)
	if math.Abs(p.LengthM()-want) > 1e-6 {
		t.Errorf("length %.2f, want %.2f", p.LengthM(), want)
	}
	// A bent path must be longer than its own chord.
	if p.LengthM() <= HaversineM(a, c) {
		t.Error("bent path should exceed the straight-line distance between its ends")
	}
}

func TestPolylineEndpointsAreExact(t *testing.T) {
	p := NewPolyline([]Point{nilufer, {Lat: 40.22, Lng: 29.01}, osmangazi})
	if got := p.At(0); got != nilufer {
		t.Errorf("At(0) = %+v, want the first point %+v", got, nilufer)
	}
	if got := p.At(1); got != osmangazi {
		t.Errorf("At(1) = %+v, want the last point %+v", got, osmangazi)
	}
}

func TestPolylineClampsOutOfRange(t *testing.T) {
	p := NewPolyline([]Point{nilufer, osmangazi})
	if got := p.At(-5); got != nilufer {
		t.Errorf("At(-5) should clamp to the start, got %+v", got)
	}
	if got := p.At(42); got != osmangazi {
		t.Errorf("At(42) should clamp to the end, got %+v", got)
	}
}

// TestPolylineDegenerateInputs guards the cases a routing backend can genuinely
// return: a single point, or a path whose points coincide.
func TestPolylineDegenerateInputs(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		p := NewPolyline(nil)
		if p.LengthM() != 0 {
			t.Errorf("empty path length %.2f, want 0", p.LengthM())
		}
		if got := p.At(0.5); got != (Point{}) {
			t.Errorf("empty path At(0.5) = %+v, want zero point", got)
		}
	})

	t.Run("single point", func(t *testing.T) {
		p := NewPolyline([]Point{nilufer})
		if p.LengthM() != 0 {
			t.Errorf("single-point length %.2f, want 0", p.LengthM())
		}
		for _, tt := range []float64{0, 0.5, 1} {
			if got := p.At(tt); got != nilufer {
				t.Errorf("At(%.1f) = %+v, want %+v", tt, got, nilufer)
			}
		}
	})

	t.Run("zero-length path", func(t *testing.T) {
		p := NewPolyline([]Point{nilufer, nilufer, nilufer})
		if p.LengthM() != 0 {
			t.Errorf("coincident points length %.2f, want 0", p.LengthM())
		}
		if got := p.At(0.5); got != nilufer {
			t.Errorf("At(0.5) = %+v, want %+v", got, nilufer)
		}
	})
}

// TestPolylineProgressesMonotonically pins the property courier movement relies
// on: advancing t must never move the courier backwards along the path.
func TestPolylineProgressesMonotonically(t *testing.T) {
	pts := []Point{
		{Lat: 40.20, Lng: 29.00},
		{Lat: 40.23, Lng: 28.98},
		{Lat: 40.24, Lng: 29.03},
		{Lat: 40.21, Lng: 29.06},
		{Lat: 40.195, Lng: 29.045},
	}
	p := NewPolyline(pts)

	prev := p.At(0)
	var travelled float64
	for i := 1; i <= 200; i++ {
		cur := p.At(float64(i) / 200)
		travelled += HaversineM(prev, cur)
		prev = cur
	}
	// Walking the path in small steps should recover its length closely; a large
	// shortfall or overshoot means At is jumping between segments.
	if rel := math.Abs(travelled-p.LengthM()) / p.LengthM(); rel > 0.01 {
		t.Errorf("stepped traversal covered %.0fm but path is %.0fm (%.1f%% off)",
			travelled, p.LengthM(), rel*100)
	}
}

func TestPolylineSplitJoinsWithoutGap(t *testing.T) {
	pts := []Point{
		{Lat: 40.20, Lng: 29.00},
		{Lat: 40.23, Lng: 28.98},
		{Lat: 40.24, Lng: 29.03},
		{Lat: 40.195, Lng: 29.045},
	}
	p := NewPolyline(pts)

	for _, tt := range []float64{0.1, 0.3, 0.5, 0.7, 0.9} {
		before, after := p.Split(tt)
		if len(before) < 2 || len(after) < 2 {
			t.Fatalf("t=%.1f: split produced %d/%d points, both need at least 2 to draw",
				tt, len(before), len(after))
		}
		// The shared split point must match exactly, or the drawn line shows a gap.
		if before[len(before)-1] != after[0] {
			t.Errorf("t=%.1f: join mismatch %+v vs %+v", tt, before[len(before)-1], after[0])
		}
		if before[0] != pts[0] {
			t.Errorf("t=%.1f: travelled portion must start at the origin", tt)
		}
		if after[len(after)-1] != pts[len(pts)-1] {
			t.Errorf("t=%.1f: remaining portion must end at the destination", tt)
		}
		// The two halves together must reconstruct the full length.
		//
		// Not exactly, though: the split point comes from Interpolate, which is
		// linear in lat/lng, while LengthM measures along great circles. Splitting
		// one segment in two therefore adds a sliver of length. Over a few km that
		// is sub-millimetre, so the tolerance is set well below anything
		// geographically meaningful rather than at floating-point epsilon.
		sum := NewPolyline(before).LengthM() + NewPolyline(after).LengthM()
		if rel := math.Abs(sum-p.LengthM()) / p.LengthM(); rel > 1e-6 {
			t.Errorf("t=%.1f: halves sum to %.4fm but path is %.4fm (%.2e relative)",
				tt, sum, p.LengthM(), rel)
		}
	}
}

func TestPolylineSplitAtEnds(t *testing.T) {
	p := NewPolyline([]Point{nilufer, {Lat: 40.22, Lng: 29.01}, osmangazi})

	before, after := p.Split(0)
	if len(before) != 1 || before[0] != nilufer {
		t.Errorf("Split(0) travelled portion should be just the origin, got %v", before)
	}
	if len(after) != 3 {
		t.Errorf("Split(0) remaining portion should be the whole path, got %d points", len(after))
	}

	before, after = p.Split(1)
	if len(before) != 3 {
		t.Errorf("Split(1) travelled portion should be the whole path, got %d points", len(before))
	}
	if len(after) != 1 || after[0] != osmangazi {
		t.Errorf("Split(1) remaining portion should be just the destination, got %v", after)
	}
}
