package routing

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"marketpaket/internal/domain"
)

// fakeOSRM returns a test server that serves the given canned OSRM response body
// for any request, so these tests exercise the parsing and traffic-application
// logic without a real OSRM instance.
func fakeOSRM(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
}

const okResponse = `{
  "code": "Ok",
  "routes": [{
    "distance": 8278.4,
    "duration": 900.0,
    "geometry": {"coordinates": [[28.9950,40.2130],[29.0100,40.2050],[29.0450,40.1950]]}
  }]
}`

func TestOSRMParsesValidResponse(t *testing.T) {
	srv := fakeOSRM(t, http.StatusOK, okResponse)
	defer srv.Close()

	o := NewOSRM(srv.URL)
	off := time.Date(2026, 8, 24, 11, 0, 0, 0, domain.TR) // off-peak, multiplier ~1.10 per traffic.go
	leg, err := o.Route(niluferMerkez, osmangaziMkz, off)
	if err != nil {
		t.Fatalf("Route: %v", err)
	}

	if leg.DistanceM != 8278.4 {
		t.Errorf("distance: got %.1f, want 8278.4 (must pass through unscaled)", leg.DistanceM)
	}

	// Duration must come from distance/SpeedKmh, NOT from the fixture's
	// duration:900.0 field -- that field models a car's free-flow speed, and
	// this project's courier is a fixed-speed moped/scooter. Asserting a
	// duration equal to 900s*multiplier would make this test pass on the exact
	// bug the type doc warns about.
	freeFlowSec := leg.DistanceM / (o.SpeedKmh * 1000 / 3600)
	wantDur := time.Duration(freeFlowSec * o.Traffic.At(off) * float64(time.Second))
	if leg.Duration != wantDur {
		t.Errorf("duration: got %v, want %v (distance/speed x traffic multiplier)", leg.Duration, wantDur)
	}
	if leg.Duration == 900*time.Second {
		t.Error("duration equals the fixture's raw OSRM duration field; it must be derived from our own speed, not OSRM's")
	}
	t.Logf("distance=%.1fm duration=%v (speed=%.0fkmh multiplier=%.2f)",
		leg.DistanceM, leg.Duration, o.SpeedKmh, o.Traffic.At(off))

	// GeoJSON gives [lng,lat]; domain.Point is {Lat,Lng}. A swap bug here would
	// place every courier in the sea off the coast of Africa (lat/lng flipped is
	// the classic version of this mistake) and nothing else would catch it.
	if len(leg.Geometry) != 3 {
		t.Fatalf("want 3 geometry points, got %d", len(leg.Geometry))
	}
	first := leg.Geometry[0]
	if first.Lat != 40.2130 || first.Lng != 28.9950 {
		t.Errorf("first point: got {Lat:%v Lng:%v}, want {Lat:40.2130 Lng:28.9950} -- "+
			"lng/lat may be swapped", first.Lat, first.Lng)
	}
}

// TestOSRMDurationUsesOurSpeedNotOSRMs is the regression test for the modelling
// bug found while verifying against the real Bursa graph: OSRM's car.lua
// profile implied ~42km/h for a real route here, while this project's courier
// speed defaults to 30km/h. Using OSRM's own duration would silently change the
// simulated vehicle class the moment -route=osrm is chosen.
func TestOSRMDurationUsesOurSpeedNotOSRMs(t *testing.T) {
	srv := fakeOSRM(t, http.StatusOK, okResponse) // duration:900 in the fixture
	defer srv.Close()

	o := NewOSRM(srv.URL)
	o.SpeedKmh = 15                                      // half the default, to make the expected value unambiguous
	now := time.Date(2026, 8, 24, 3, 0, 0, 0, domain.TR) // multiplier 1.0 at 03:00

	leg, err := o.Route(niluferMerkez, osmangaziMkz, now)
	if err != nil {
		t.Fatal(err)
	}
	// 15.0, not 15: an untyped-int expression here (15 * 1000 / 3600) would
	// constant-fold as INTEGER division -- 15000/3600 truncates to 4, not
	// 4.1667 -- giving a "want" computed from speed 15/4=3.75x too slow and
	// silently passing the test against the wrong number. Production code
	// avoids this because o.SpeedKmh is a typed float64 variable, not a
	// constant, so its arithmetic is float from the first multiply.
	want := time.Duration(leg.DistanceM / (15.0 * 1000 / 3600) * float64(time.Second))
	if leg.Duration != want {
		t.Errorf("got %v, want %v (distance %vm at 15km/h)", leg.Duration, want, leg.DistanceM)
	}
	// Halving SpeedKmh must roughly double the duration a full-speed run gives.
	o2 := NewOSRM(srv.URL)
	fullSpeed, _ := o2.Route(niluferMerkez, osmangaziMkz, now)
	if leg.Duration < fullSpeed.Duration*19/10 {
		t.Errorf("half speed should take about 2x as long: half=%v full-speed=%v", leg.Duration, fullSpeed.Duration)
	}
}

// TestOSRMAppliesTrafficToDurationOnlyNotDistance is the property that keeps
// "how long the road is" and "how congested it is" independently swappable, the
// same separation Analytic maintains.
func TestOSRMAppliesTrafficToDurationOnlyNotDistance(t *testing.T) {
	srv := fakeOSRM(t, http.StatusOK, okResponse)
	defer srv.Close()
	o := NewOSRM(srv.URL)

	offPeak := time.Date(2026, 8, 24, 11, 0, 0, 0, domain.TR)
	peak := time.Date(2026, 8, 24, 18, 0, 0, 0, domain.TR)

	legOff, err := o.Route(niluferMerkez, osmangaziMkz, offPeak)
	if err != nil {
		t.Fatal(err)
	}
	legPeak, err := o.Route(niluferMerkez, osmangaziMkz, peak)
	if err != nil {
		t.Fatal(err)
	}

	if legOff.DistanceM != legPeak.DistanceM {
		t.Errorf("distance must not change with time of day: off=%.1f peak=%.1f",
			legOff.DistanceM, legPeak.DistanceM)
	}
	if legPeak.Duration <= legOff.Duration {
		t.Errorf("peak duration %v should exceed off-peak %v", legPeak.Duration, legOff.Duration)
	}
	t.Logf("off-peak=%v peak=%v (distance unchanged at %.0fm)", legOff.Duration, legPeak.Duration, legOff.DistanceM)
}

func TestOSRMRejectsNonOkCode(t *testing.T) {
	srv := fakeOSRM(t, http.StatusOK, `{"code":"NoRoute","message":"no route between points"}`)
	defer srv.Close()

	_, err := NewOSRM(srv.URL).Route(niluferMerkez, osmangaziMkz, time.Now())
	if err == nil {
		t.Fatal("want an error for a non-Ok OSRM response code")
	}
	if !strings.Contains(err.Error(), "no route") {
		t.Errorf("error should surface OSRM's message, got: %v", err)
	}
}

func TestOSRMRejectsEmptyRouteList(t *testing.T) {
	srv := fakeOSRM(t, http.StatusOK, `{"code":"Ok","routes":[]}`)
	defer srv.Close()

	if _, err := NewOSRM(srv.URL).Route(niluferMerkez, osmangaziMkz, time.Now()); err == nil {
		t.Fatal("want an error when routes is empty despite code=Ok")
	}
}

func TestOSRMRejectsMalformedJSON(t *testing.T) {
	srv := fakeOSRM(t, http.StatusOK, `{not json`)
	defer srv.Close()

	if _, err := NewOSRM(srv.URL).Route(niluferMerkez, osmangaziMkz, time.Now()); err == nil {
		t.Fatal("want an error for malformed JSON")
	}
}

// TestOSRMTimesOutRatherThanHanging is the property the whole design depends on:
// a stalled OSRM must fail the tick, not freeze it.
func TestOSRMTimesOutRatherThanHanging(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block
	}))
	// Defers run LIFO: close(block) must run BEFORE srv.Close(), or Close()
	// blocks waiting for the still-hanging handler to finish -- which it never
	// does, since nothing has released it yet. Declaring srv.Close() first and
	// close(block) second is what makes that ordering happen.
	defer srv.Close()
	defer close(block)

	o := NewOSRM(srv.URL)
	o.Client.Timeout = 100 * time.Millisecond // don't make the test wait 2 real seconds

	start := time.Now()
	_, err := o.Route(niluferMerkez, osmangaziMkz, time.Now())
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("want a timeout error, got nil")
	}
	if elapsed > time.Second {
		t.Errorf("Route took %v to fail; the client timeout is not being enforced", elapsed)
	}
	t.Logf("timed out correctly after %v: %v", elapsed, err)
}

// TestOSRMDegenerateGeometryStillSatisfiesTwoPointContract guards the polyline
// consumer's invariant (domain.NewPolyline documents needing >=2 points) against
// an OSRM response with a same-point route.
func TestOSRMDegenerateGeometryStillSatisfiesTwoPointContract(t *testing.T) {
	srv := fakeOSRM(t, http.StatusOK, `{
      "code": "Ok",
      "routes": [{"distance": 0, "duration": 0, "geometry": {"coordinates": [[29.0,40.2]]}}]
    }`)
	defer srv.Close()

	leg, err := NewOSRM(srv.URL).Route(niluferMerkez, niluferMerkez, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(leg.Geometry) < 2 {
		t.Fatalf("want at least 2 geometry points even for a degenerate route, got %d", len(leg.Geometry))
	}
}

// TestCoordPairFormatsLiterally guards the regression this function's doc comment
// warns about: url.QueryEscape-ing the coordinate string turns the comma OSRM
// needs as a structural separator into %2C, which breaks every real request.
// httptest cannot catch this (it receives whatever URL net/http sends), so the
// format is asserted directly.
func TestCoordPairFormatsLiterally(t *testing.T) {
	got := coordPair(domain.Point{Lat: 40.2130, Lng: 28.9950}, domain.Point{Lat: 40.1950, Lng: 29.0450})
	if strings.Contains(got, "%2C") || strings.Contains(got, "%3B") {
		t.Fatalf("coordinate path must not be percent-encoded, got %q", got)
	}
	if !strings.Contains(got, ",") || !strings.Contains(got, ";") {
		t.Fatalf("want literal ',' and ';' separators, got %q", got)
	}
	t.Log(got)
}

// TestOSRMNameIdentifiesBackend guards the provenance mechanism every report
// depends on: a reported result must say which backend produced it.
func TestOSRMNameIdentifiesBackend(t *testing.T) {
	name := NewOSRM("http://localhost:5000").Name()
	if !strings.Contains(name, "localhost:5000") {
		t.Errorf("Name() should identify the backend URL, got %q", name)
	}
}

// sanity: confirm the fixture actually round-trips through encoding/json the way
// the production decoder expects, catching a typo'd struct tag early.
func TestOSRMResponseFixtureIsWellFormed(t *testing.T) {
	var body osrmResponse
	if err := json.Unmarshal([]byte(okResponse), &body); err != nil {
		t.Fatalf("fixture does not parse: %v", err)
	}
	if body.Code != "Ok" || len(body.Routes) != 1 {
		t.Fatalf("fixture parsed unexpectedly: %+v", body)
	}
}
