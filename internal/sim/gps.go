package sim

import (
	"time"

	"marketpaket/internal/domain"
)

// GPSPoint is one real device location fix, sent by a courier's own phone
// browser (see cmd/api's POST /api/courier/{id}/location). It is kept
// entirely separate from domain.Courier -- see World.gpsHistory's doc for why
// -- and separate from the simulated leg (LegProgress in runner.go): one is
// the model's belief about where a courier is, the other is a real device
// reporting where it actually is. The dashboard draws both, deliberately, so
// the two can be told apart.
type GPSPoint struct {
	Pos      domain.Point `json:"pos"`
	SpeedMPS float64      `json:"speedMps"`

	// RealTime is the phone's own wall-clock instant; SimTime is what the
	// simulation clock read at that same moment (sc.Clock.Now()). Both are
	// stamped at ingestion because RealTime can never be recovered later if
	// only SimTime were kept -- cheap to capture now, impossible to backfill,
	// and exactly what a future real-vs-simulated deviation comparison
	// (deferred; not built yet) would need.
	RealTime time.Time `json:"realTime"`
	SimTime  time.Time `json:"simTime"`
}

// gpsTrailLen bounds each courier's in-memory GPS history to a short trail --
// at one fix every 5s, 20 points is the last ~100s. Enough for the dashboard
// to draw a recent breadcrumb behind the live marker; this project keeps no
// historical GPS store by design, so it is not meant to be more than that.
const gpsTrailLen = 20

// AddGPS appends one real location fix for a courier, trimming to the most
// recent gpsTrailLen points.
//
// This has its own lock (gpsMu), deliberately separate from World.mu. GPS
// fixes arrive from an HTTP handler on whatever cadence a real phone chooses,
// completely decoupled from the deterministic tick loop that World.mu
// protects -- a separate lock means a burst of location posts can never
// contend with, or be blocked by, a running simulation tick.
func (w *World) AddGPS(courierID string, p GPSPoint) {
	w.gpsMu.Lock()
	defer w.gpsMu.Unlock()
	if w.gpsHistory == nil {
		w.gpsHistory = make(map[string][]GPSPoint)
	}
	pts := append(w.gpsHistory[courierID], p)
	if len(pts) > gpsTrailLen {
		pts = pts[len(pts)-gpsTrailLen:]
	}
	w.gpsHistory[courierID] = pts
}

// LatestGPS returns a courier's most recent real device fix, if any has
// arrived yet.
func (w *World) LatestGPS(courierID string) (GPSPoint, bool) {
	w.gpsMu.RLock()
	defer w.gpsMu.RUnlock()
	pts := w.gpsHistory[courierID]
	if len(pts) == 0 {
		return GPSPoint{}, false
	}
	return pts[len(pts)-1], true
}

// GPSTrail returns a courier's recent real device fixes, oldest first, for
// drawing the dashboard's breadcrumb line behind the live marker.
func (w *World) GPSTrail(courierID string) []GPSPoint {
	w.gpsMu.RLock()
	defer w.gpsMu.RUnlock()
	pts := w.gpsHistory[courierID]
	out := make([]GPSPoint, len(pts))
	copy(out, pts)
	return out
}
