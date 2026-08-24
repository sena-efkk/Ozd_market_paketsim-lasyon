package routing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"time"

	"marketpaket/internal/domain"
)

// GoogleAPIKeyEnv is the only place a Google Maps Platform key may come from.
//
// It must never be a struct field with a hardcoded default, a value in a seed
// file, or anything else that could end up in a commit: this repository is
// public, and a key committed to it is a key exposed to the world within
// seconds of the push reaching GitHub. Google's own scanners find leaked keys
// in public repos automatically.
const GoogleAPIKeyEnv = "GOOGLE_MAPS_API_KEY"

// DefaultGoogleTimeout bounds one Routes API call. A stalled call must fail the
// tick, not hang it -- the same reasoning as OSRM's timeout.
const DefaultGoogleTimeout = 3 * time.Second

// Google queries the Google Maps Platform Routes API (v2, computeRoutes) for
// real road geometry, real distance, and a REAL live traffic ratio.
//
// It applies the same distance-vs-speed separation as OSRM, for the same
// reason, but the traffic side of that separation is different and worth
// spelling out. computeRoutes with routingPreference=TRAFFIC_AWARE returns two
// duration figures for the identical route: `duration` (with Google's live
// traffic applied) and `staticDuration` (free-flow, no traffic). Their ratio is
// a REAL, MEASURED congestion factor for this exact road at this exact moment --
// not the hand-tuned hour-of-day guess in traffic.go. That ratio is applied to
// OUR OWN speed-based free-flow duration (distance/SpeedKmh), not to Google's
// own free-flow duration, for the same reason OSRM's own duration is discarded:
// Google's DRIVE profile assumes a car's speed, and this project's courier is a
// fixed-speed moped/scooter. The congestion RATIO transfers reasonably between
// vehicle classes (a road 65% slower than free-flow for cars is roughly as
// congested for anything sharing that road); the absolute car speed does not.
// googleEndpoint is the real Routes API origin. It is a var, not a literal
// inline in Route(), so tests can point Google at a local httptest.Server by
// setting the Endpoint field -- a plain configuration seam, not an HTTP
// transport that rewrites request hosts. An earlier version of this file used
// exactly that kind of rewriting RoundTripper for tests, and on this machine
// the resulting test binary was reliably blocked outright by an Application
// Control policy, almost certainly because host-rewriting HTTP interception is
// a recognisable proxy/MITM pattern. Swapping to a configurable endpoint field
// removed the behaviour that triggered it and is the more testable design
// regardless.
const googleEndpoint = "https://routes.googleapis.com/directions/v2:computeRoutes"

type Google struct {
	APIKey   string
	Client   *http.Client
	SpeedKmh float64
	// Endpoint defaults to the real API. Tests override it.
	Endpoint string
}

// NewGoogle returns a provider using the key from GoogleAPIKeyEnv. It returns an
// error rather than a half-built provider so a missing key fails at startup,
// clearly, instead of as a mysterious routing_failed on the first order.
func NewGoogle() (*Google, error) {
	key := os.Getenv(GoogleAPIKeyEnv)
	if key == "" {
		return nil, fmt.Errorf("routing: %s is not set -- export it in your shell, "+
			"never write it into a file in this repository", GoogleAPIKeyEnv)
	}
	return &Google{
		APIKey:   key,
		Client:   &http.Client{Timeout: DefaultGoogleTimeout},
		SpeedKmh: DefaultSpeedKmh,
		Endpoint: googleEndpoint,
	}, nil
}

type googleRouteRequest struct {
	Origin            googleWaypoint `json:"origin"`
	Destination       googleWaypoint `json:"destination"`
	TravelMode        string         `json:"travelMode"`
	RoutingPreference string         `json:"routingPreference"`
	PolylineQuality   string         `json:"polylineQuality"`
	PolylineEncoding  string         `json:"polylineEncoding"`
}

type googleWaypoint struct {
	Location googleLocation `json:"location"`
}

type googleLocation struct {
	LatLng googleLatLng `json:"latLng"`
}

type googleLatLng struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

type googleRouteResponse struct {
	Routes []struct {
		DistanceMeters float64 `json:"distanceMeters"`
		Duration       string  `json:"duration"`       // e.g. "823s", traffic-aware
		StaticDuration string  `json:"staticDuration"` // e.g. "612s", free-flow
		Polyline       struct {
			GeoJSONLinestring struct {
				Coordinates [][2]float64 `json:"coordinates"` // [lng, lat]
			} `json:"geoJsonLinestring"`
		} `json:"polyline"`
	} `json:"routes"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (g *Google) Route(from, to domain.Point, depart time.Time) (Leg, error) {
	body := googleRouteRequest{
		Origin:            googleWaypoint{googleLocation{googleLatLng{from.Lat, from.Lng}}},
		Destination:       googleWaypoint{googleLocation{googleLatLng{to.Lat, to.Lng}}},
		TravelMode:        "DRIVE",
		RoutingPreference: "TRAFFIC_AWARE",
		PolylineQuality:   "OVERVIEW",
		// Ask for a decoded coordinate list directly. Google's alternative,
		// ENCODED_POLYLINE, needs a separate decoder for its proprietary varint
		// format -- an easy place to introduce a subtle geometry bug for no
		// benefit here, since GEO_JSON_LINESTRING gives plain [lng,lat] pairs.
		PolylineEncoding: "GEO_JSON_LINESTRING",
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return Leg{}, fmt.Errorf("google: encode request: %w", err)
	}

	endpoint := g.Endpoint
	if endpoint == "" {
		endpoint = googleEndpoint
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return Leg{}, fmt.Errorf("google: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Goog-Api-Key", g.APIKey)
	// The API refuses to return any route fields at all without an explicit
	// field mask, by design (it bills partly by response size).
	req.Header.Set("X-Goog-FieldMask",
		"routes.distanceMeters,routes.duration,routes.staticDuration,routes.polyline.geoJsonLinestring")

	resp, err := g.Client.Do(req)
	if err != nil {
		return Leg{}, fmt.Errorf("google: request failed: %w", err)
	}
	defer resp.Body.Close()

	var out googleRouteResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return Leg{}, fmt.Errorf("google: decode response: %w", err)
	}
	if out.Error != nil {
		return Leg{}, fmt.Errorf("google: %s", out.Error.Message)
	}
	if len(out.Routes) == 0 {
		return Leg{}, fmt.Errorf("google: no route found")
	}
	r := out.Routes[0]

	trafficSec, err := parseGoogleDuration(r.Duration)
	if err != nil {
		return Leg{}, fmt.Errorf("google: parse duration: %w", err)
	}
	freeFlowSec, err := parseGoogleDuration(r.StaticDuration)
	if err != nil {
		return Leg{}, fmt.Errorf("google: parse staticDuration: %w", err)
	}
	congestion := 1.0
	if freeFlowSec > 0 {
		congestion = trafficSec / freeFlowSec
	}
	if congestion < 1 {
		congestion = 1 // guard against a rounding artefact reporting negative delay
	}

	geom := make([]domain.Point, len(r.Polyline.GeoJSONLinestring.Coordinates))
	for i, c := range r.Polyline.GeoJSONLinestring.Coordinates {
		geom[i] = domain.Point{Lat: c[1], Lng: c[0]}
	}
	if len(geom) < 2 {
		geom = []domain.Point{from, to}
	}

	// Our own vehicle speed, Google's real live congestion ratio applied on top
	// -- never Google's own car-profile duration. See the type doc.
	ourFreeFlowSec := r.DistanceMeters / (g.SpeedKmh * 1000 / 3600)
	return Leg{
		DistanceM: r.DistanceMeters,
		Duration:  time.Duration(ourFreeFlowSec * congestion * float64(time.Second)),
		Geometry:  geom,
	}, nil
}

func (g *Google) Name() string {
	return "google-routes(traffic=live)"
}

// parseGoogleDuration parses the API's "823s" duration strings. It deliberately
// does not use time.ParseDuration: that also accepts "823ms", "823h" and mixed
// units like "1h2m3s", any of which silently succeeding here would misparse a
// response the API never actually sends and turn a format change into a wrong
// number instead of a caught error.
//
// It also deliberately does not use fmt.Sscanf with "%g": Sscanf matches the
// longest valid numeric PREFIX and reports success even when trailing input is
// left over, so scanning "823m" (from stripping one trailing char off "823ms")
// happily returns 823 and silently discards the "m" -- misreading milliseconds
// as seconds. strconv.ParseFloat requires the entire string to be a valid
// number, which is what actually rejects a wrong unit instead of guessing past
// it. This exact bug shipped and was only caught by a test asserting "823ms"
// must error, not by inspection.
func parseGoogleDuration(s string) (float64, error) {
	if len(s) < 2 || s[len(s)-1] != 's' {
		return 0, fmt.Errorf("want a trailing 's' duration like \"823s\", got %q", s)
	}
	secs, err := strconv.ParseFloat(s[:len(s)-1], 64)
	if err != nil {
		return 0, fmt.Errorf("%q: %w", s, err)
	}
	return secs, nil
}
