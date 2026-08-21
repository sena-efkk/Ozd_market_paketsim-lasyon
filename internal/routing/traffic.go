package routing

import "time"

// Traffic scales free-flow travel time by time of day.
//
// IMPORTANT: these multipliers are a HAND-TUNED PARAMETRIC MODEL, not
// measurements. They encode the assumption that Bursa congests around the
// 08:00-09:30 and 17:00-19:30 commutes. No traffic API was consulted. Any result
// produced with this model must be reported as model output, never as observed
// travel time. Calibrating it against a real routing API is roadmap item 4.
type Traffic struct {
	Weekday [24]float64
	Weekend [24]float64
}

// DefaultTraffic is the Bursa assumption described above.
func DefaultTraffic() Traffic {
	return Traffic{
		//         00    01    02    03    04    05    06    07    08    09    10    11
		Weekday: [24]float64{
			1.00, 1.00, 1.00, 1.00, 1.00, 1.02, 1.08, 1.28, 1.55, 1.40, 1.15, 1.10,
			//     12    13    14    15    16    17    18    19    20    21    22    23
			1.22, 1.20, 1.10, 1.16, 1.32, 1.60, 1.65, 1.38, 1.15, 1.05, 1.00, 1.00,
		},
		Weekend: [24]float64{
			1.00, 1.00, 1.00, 1.00, 1.00, 1.00, 1.02, 1.05, 1.08, 1.10, 1.14, 1.18,
			1.22, 1.26, 1.28, 1.28, 1.30, 1.30, 1.24, 1.16, 1.10, 1.04, 1.00, 1.00,
		},
	}
}

// At returns the multiplier for when. Always >= 1.
func (t Traffic) At(when time.Time) float64 {
	h := when.Hour()
	var m float64
	switch when.Weekday() {
	case time.Saturday, time.Sunday:
		m = t.Weekend[h]
	default:
		m = t.Weekday[h]
	}
	if m < 1 {
		return 1
	}
	return m
}

// Peak reports whether when falls in a congestion peak. Used by the UI to label
// why an ETA is long.
func (t Traffic) Peak(when time.Time) bool { return t.At(when) >= 1.30 }
