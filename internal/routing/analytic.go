package routing

import (
	"fmt"
	"time"

	"marketpaket/internal/domain"
)

// DefaultDetourFactor scales straight-line distance up to road distance. 1.35 is
// a common urban circuity figure; it is an assumption, not a measurement.
const DefaultDetourFactor = 1.35

// DefaultSpeedKmh is free-flow scooter speed on city roads, before traffic.
const DefaultSpeedKmh = 30.0

// Analytic derives legs from great-circle distance, a detour factor and the
// traffic model. It needs no infrastructure and never fails, which makes it the
// default backend: the whole system stays demoable with no network at all.
type Analytic struct {
	DetourFactor float64
	SpeedKmh     float64
	Traffic      Traffic
}

// NewAnalytic returns a provider with the default parameters.
func NewAnalytic() *Analytic {
	return &Analytic{
		DetourFactor: DefaultDetourFactor,
		SpeedKmh:     DefaultSpeedKmh,
		Traffic:      DefaultTraffic(),
	}
}

func (a *Analytic) Route(from, to domain.Point, depart time.Time) (Leg, error) {
	dist := domain.HaversineM(from, to) * a.DetourFactor
	effSpeed := a.SpeedKmh / a.Traffic.At(depart) // km/h after congestion
	secs := dist / (effSpeed * 1000 / 3600)
	return Leg{
		DistanceM: dist,
		Duration:  time.Duration(secs * float64(time.Second)),
		// Two points: this provider knows no road shape. DistanceM is still the
		// detour-inflated figure, so the drawn line is shorter than the distance
		// charged -- honest for a model that estimates road length without
		// knowing the road.
		Geometry: []domain.Point{from, to},
	}, nil
}

func (a *Analytic) Name() string {
	return fmt.Sprintf("analytic(detour=%.2f,speed=%.0fkmh,traffic=parametric)",
		a.DetourFactor, a.SpeedKmh)
}
