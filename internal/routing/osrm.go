package routing

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"marketpaket/internal/domain"
)

// DefaultOSRMTimeout bounds a single route request. Local OSRM answers in
// milliseconds; if it does not answer at all, the calling simulation tick must
// not hang waiting for it -- a stalled network provider must fail fast into the
// existing routing_failed hard constraint rather than freeze the run.
const DefaultOSRMTimeout = 2 * time.Second

// OSRM queries a self-hosted OSRM instance (osrm-routed) for real road geometry
// and distance.
//
// It deliberately DISCARDS OSRM's own duration. Verifying this against the real
// Bursa graph is what surfaced the reason: for Nilufer Merkez -> Osmangazi
// Merkez, OSRM's car.lua profile reported 6.44km in 9.2 minutes free-flow --
// about 42 km/h. This project's couriers are modelled as a moped/scooter at a
// fixed, adjustable SpeedKmh (30 by default), not a car obeying posted speed
// limits. Taking OSRM's duration as-is would silently swap the vehicle class the
// moment -route=osrm is chosen, and every downstream number (courier idle time,
// picking-vs-ride overlap, ETA) is built on that speed assumption meaning the
// same thing everywhere. So OSRM supplies the one fact it is authoritative on
// -- real road distance and geometry, replacing the haversine*1.35 estimate --
// and duration is still ours to compute: distance / SpeedKmh, then the same
// hour-of-day Traffic multiplier Analytic applies. "How long the road is" and
// "how fast our courier covers it" stay two separately swappable concerns,
// exactly as they are for Analytic; OSRM only improves the first one.
type OSRM struct {
	// BaseURL is the osrm-routed origin, e.g. "http://localhost:5000". No
	// trailing slash.
	BaseURL  string
	Client   *http.Client
	Traffic  Traffic
	SpeedKmh float64 // this project's courier speed assumption, not OSRM's
}

// NewOSRM returns a provider pointed at baseURL with the default timeout,
// traffic model and courier speed.
func NewOSRM(baseURL string) *OSRM {
	return &OSRM{
		BaseURL:  baseURL,
		Client:   &http.Client{Timeout: DefaultOSRMTimeout},
		Traffic:  DefaultTraffic(),
		SpeedKmh: DefaultSpeedKmh,
	}
}

// osrmResponse is the subset of the OSRM /route/v1 response this needs.
type osrmResponse struct {
	Code   string `json:"code"`
	Routes []struct {
		Distance float64 `json:"distance"` // metres
		Duration float64 `json:"duration"` // seconds, free-flow
		Geometry struct {
			// [lng, lat] pairs, per GeoJSON convention -- the opposite order from
			// this project's domain.Point{Lat, Lng}.
			Coordinates [][2]float64 `json:"coordinates"`
		} `json:"geometry"`
	} `json:"routes"`
	Message string `json:"message"`
}

func (o *OSRM) Route(from, to domain.Point, depart time.Time) (Leg, error) {
	u := fmt.Sprintf("%s/route/v1/driving/%s?overview=full&geometries=geojson",
		o.BaseURL, coordPair(from, to))

	resp, err := o.Client.Get(u)
	if err != nil {
		return Leg{}, fmt.Errorf("osrm: request failed: %w", err)
	}
	defer resp.Body.Close()

	var body osrmResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return Leg{}, fmt.Errorf("osrm: decode response: %w", err)
	}
	if body.Code != "Ok" {
		msg := body.Message
		if msg == "" {
			msg = body.Code
		}
		return Leg{}, fmt.Errorf("osrm: %s", msg)
	}
	if len(body.Routes) == 0 {
		return Leg{}, fmt.Errorf("osrm: no route found")
	}
	r := body.Routes[0]

	geom := make([]domain.Point, len(r.Geometry.Coordinates))
	for i, c := range r.Geometry.Coordinates {
		geom[i] = domain.Point{Lat: c[1], Lng: c[0]}
	}
	if len(geom) < 2 {
		// A degenerate response (e.g. from==to) still needs both endpoints for
		// the caller's polyline contract.
		geom = []domain.Point{from, to}
	}

	// r.Duration (OSRM's own free-flow estimate, a car's speed) is intentionally
	// unused -- see the type doc. Duration is derived from the real distance at
	// OUR courier speed, the same formula Analytic uses, so switching providers
	// changes the road distance/shape without silently changing what kind of
	// vehicle is being simulated.
	freeFlowSec := r.Distance / (o.SpeedKmh * 1000 / 3600)
	return Leg{
		DistanceM: r.Distance,
		// Scale to nanoseconds BEFORE truncating to an int64 Duration, matching
		// Analytic's conversion. Truncating to whole seconds first and then
		// multiplying by time.Second (an easy mistake here) silently drops
		// sub-second precision on every single leg.
		Duration: time.Duration(freeFlowSec * o.Traffic.At(depart) * float64(time.Second)),
		Geometry: geom,
	}, nil
}

func (o *OSRM) Name() string {
	return fmt.Sprintf("osrm(%s,traffic=parametric)", o.BaseURL)
}

// coordPair formats two points as OSRM's "lng,lat;lng,lat" path segment.
//
// The comma and semicolon here are OSRM's own structural separators, not data
// to escape: OSRM's router splits the raw path on literal ',' and ';'. Passing
// this through url.QueryEscape (an earlier version of this function did) turns
// the comma into %2C, which OSRM cannot parse as a coordinate pair -- every
// request would fail. Only plain digits, '.', and '-' ever appear here, so no
// escaping is needed at all.
func coordPair(a, b domain.Point) string {
	return fmt.Sprintf("%f,%f;%f,%f", a.Lng, a.Lat, b.Lng, b.Lat)
}
