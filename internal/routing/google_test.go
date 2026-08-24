package routing

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeGoogle serves a canned computeRoutes response and hands back a Google
// provider pointed at it via the Endpoint field -- these tests never touch the
// network or the real API key.
func fakeGoogle(t *testing.T, status int, body string) (*Google, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	g := &Google{
		APIKey:   "test-key-not-real",
		SpeedKmh: DefaultSpeedKmh,
		Client:   &http.Client{},
		Endpoint: srv.URL,
	}
	return g, srv
}

const googleOkResponse = `{
  "routes": [{
    "distanceMeters": 6396,
    "duration": "823s",
    "staticDuration": "612s",
    "polyline": {"geoJsonLinestring": {"coordinates": [[28.995,40.213],[29.01,40.205],[29.045,40.195]]}}
  }]
}`

func TestGoogleParsesValidResponse(t *testing.T) {
	g, srv := fakeGoogle(t, http.StatusOK, googleOkResponse)
	defer srv.Close()

	leg, err := g.Route(niluferMerkez, osmangaziMkz, time.Now())
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if leg.DistanceM != 6396 {
		t.Errorf("distance: got %.0f, want 6396 (must pass through unscaled)", leg.DistanceM)
	}

	// duration (823s) / staticDuration (612s) = 1.3448... congestion ratio,
	// applied to OUR speed's free-flow time, not Google's 612s.
	ourFreeFlow := leg.DistanceM / (g.SpeedKmh * 1000 / 3600)
	wantRatio := 823.0 / 612.0
	want := time.Duration(ourFreeFlow * wantRatio * float64(time.Second))
	if leg.Duration != want {
		t.Errorf("duration: got %v, want %v (our speed x congestion ratio)", leg.Duration, want)
	}
	if leg.Duration == 823*time.Second {
		t.Error("duration equals Google's own traffic-aware seconds; it must be derived from our speed, " +
			"scaled by Google's congestion RATIO, not from Google's car-profile duration directly")
	}
	t.Logf("distance=%.0fm duration=%v (congestion ratio %.3f)", leg.DistanceM, leg.Duration, wantRatio)

	if len(leg.Geometry) != 3 {
		t.Fatalf("want 3 geometry points, got %d", len(leg.Geometry))
	}
	if leg.Geometry[0].Lat != 40.213 || leg.Geometry[0].Lng != 28.995 {
		t.Errorf("first point %+v: lng/lat may be swapped", leg.Geometry[0])
	}
}

// TestGoogleAppliesRatioNotAbsoluteDuration is the regression test for the same
// class of modelling bug OSRM had: Google's DRIVE profile assumes a car, and
// this project's courier is a fixed-speed moped/scooter. Only the congestion
// RATIO (duration/staticDuration) is real-world signal worth borrowing; the
// absolute duration is the wrong vehicle's speed.
func TestGoogleAppliesRatioNotAbsoluteDuration(t *testing.T) {
	g, srv := fakeGoogle(t, http.StatusOK, googleOkResponse)
	defer srv.Close()

	g.SpeedKmh = 15 // half the default
	leg, err := g.Route(niluferMerkez, osmangaziMkz, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	g2, srv2 := fakeGoogle(t, http.StatusOK, googleOkResponse)
	defer srv2.Close()
	fullSpeed, err := g2.Route(niluferMerkez, osmangaziMkz, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// Halving our speed must roughly double our duration; Google's absolute
	// 823s must not leak through regardless of our configured speed.
	if leg.Duration < fullSpeed.Duration*19/10 {
		t.Errorf("half speed should take about 2x as long: half=%v full=%v", leg.Duration, fullSpeed.Duration)
	}
}

func TestGoogleCongestionRatioNeverBelowOne(t *testing.T) {
	// A pathological response where staticDuration slightly exceeds duration
	// (rounding at Google's end) must not produce a negative-delay (sub-1x) leg.
	g, srv := fakeGoogle(t, http.StatusOK, `{
      "routes": [{"distanceMeters": 1000, "duration": "100s", "staticDuration": "105s",
                   "polyline": {"geoJsonLinestring": {"coordinates": [[29.0,40.2],[29.01,40.21]]}}}]
    }`)
	defer srv.Close()

	leg, err := g.Route(niluferMerkez, osmangaziMkz, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	freeFlow := time.Duration(leg.DistanceM / (g.SpeedKmh * 1000 / 3600) * float64(time.Second))
	if leg.Duration < freeFlow {
		t.Errorf("duration %v must never be faster than our own free-flow %v", leg.Duration, freeFlow)
	}
}

func TestGoogleSurfacesAPIError(t *testing.T) {
	g, srv := fakeGoogle(t, http.StatusOK, `{"error": {"message": "API key not valid"}}`)
	defer srv.Close()

	_, err := g.Route(niluferMerkez, osmangaziMkz, time.Now())
	if err == nil {
		t.Fatal("want an error when the response carries an error field")
	}
	if !strings.Contains(err.Error(), "API key not valid") {
		t.Errorf("error should surface Google's message, got: %v", err)
	}
}

func TestGoogleRejectsEmptyRouteList(t *testing.T) {
	g, srv := fakeGoogle(t, http.StatusOK, `{"routes": []}`)
	defer srv.Close()
	if _, err := g.Route(niluferMerkez, osmangaziMkz, time.Now()); err == nil {
		t.Fatal("want an error when routes is empty")
	}
}

func TestGoogleRejectsMalformedJSON(t *testing.T) {
	g, srv := fakeGoogle(t, http.StatusOK, `{not json`)
	defer srv.Close()
	if _, err := g.Route(niluferMerkez, osmangaziMkz, time.Now()); err == nil {
		t.Fatal("want an error for malformed JSON")
	}
}

func TestGoogleTimesOutRatherThanHanging(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block
	}))
	defer srv.Close()
	defer close(block)

	g := &Google{
		APIKey:   "test-key-not-real",
		SpeedKmh: DefaultSpeedKmh,
		Client:   &http.Client{Timeout: 100 * time.Millisecond},
		Endpoint: srv.URL,
	}

	start := time.Now()
	_, err := g.Route(niluferMerkez, osmangaziMkz, time.Now())
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("want a timeout error")
	}
	if elapsed > time.Second {
		t.Errorf("took %v to fail; timeout is not enforced", elapsed)
	}
}

func TestGoogleDegenerateGeometryStillSatisfiesTwoPointContract(t *testing.T) {
	g, srv := fakeGoogle(t, http.StatusOK, `{
      "routes": [{"distanceMeters": 0, "duration": "0s", "staticDuration": "0s",
                   "polyline": {"geoJsonLinestring": {"coordinates": [[29.0,40.2]]}}}]
    }`)
	defer srv.Close()
	leg, err := g.Route(niluferMerkez, niluferMerkez, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(leg.Geometry) < 2 {
		t.Fatalf("want at least 2 geometry points, got %d", len(leg.Geometry))
	}
}

// TestParseGoogleDuration guards a real footgun: time.ParseDuration would
// silently accept "823ms" or "1h2m3s", neither of which Google's API sends but
// either of which would misparse without an error if this used that parser.
func TestParseGoogleDuration(t *testing.T) {
	cases := []struct {
		in      string
		want    float64
		wantErr bool
	}{
		{"823s", 823, false},
		{"0s", 0, false},
		{"1.5s", 1.5, false},
		{"823ms", 0, true},  // wrong unit, must be rejected not misparsed
		{"1h2m3s", 0, true}, // mixed units, must be rejected not misparsed
		{"823", 0, true},    // missing unit
		{"", 0, true},
	}
	for _, c := range cases {
		got, err := parseGoogleDuration(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("parseGoogleDuration(%q): want error, got %v", c.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseGoogleDuration(%q): unexpected error: %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("parseGoogleDuration(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestNewGoogleRequiresEnvVar(t *testing.T) {
	t.Setenv(GoogleAPIKeyEnv, "")
	if _, err := NewGoogle(); err == nil {
		t.Fatal("want an error when GOOGLE_MAPS_API_KEY is unset")
	} else {
		t.Logf("correctly rejected: %v", err)
	}

	t.Setenv(GoogleAPIKeyEnv, "some-key")
	g, err := NewGoogle()
	if err != nil {
		t.Fatalf("unexpected error with the env var set: %v", err)
	}
	if g.APIKey != "some-key" {
		t.Errorf("APIKey = %q, want it read from the env var", g.APIKey)
	}
}

func TestGoogleNameDoesNotLeakTheKey(t *testing.T) {
	g := &Google{APIKey: "super-secret-value"}
	if strings.Contains(g.Name(), "super-secret-value") {
		t.Fatal("Name() must never include the API key -- it can end up in logs")
	}
}
