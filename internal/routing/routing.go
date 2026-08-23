// Package routing turns coordinate pairs into travel distance and duration.
package routing

import (
	"time"

	"marketpaket/internal/domain"
)

// Leg is one point-to-point trip.
type Leg struct {
	DistanceM float64       `json:"distanceM"`
	Duration  time.Duration `json:"duration"`

	// Geometry is the path actually travelled, origin first and destination
	// last. Every provider must return at least those two points; an analytic
	// provider returns exactly them, a road-network provider returns the full
	// polyline.
	//
	// It exists so the courier can be advanced ALONG the route rather than along
	// the straight line between its endpoints, which is what makes a drawn route
	// and a "how far along is it" figure mean anything.
	Geometry []domain.Point `json:"geometry"`
}

// Provider computes a leg. depart matters because travel time is
// time-of-day dependent.
//
// The interface exists so the engine never depends on a routing backend: the
// default is an analytic model needing no infrastructure, and a road-network
// backend (OSRM) or a commercial API can replace it without touching the
// optimizer.
type Provider interface {
	Route(a, b domain.Point, depart time.Time) (Leg, error)

	// Name identifies the backend in run metadata, so a reported result always
	// says how its travel times were produced.
	Name() string
}
