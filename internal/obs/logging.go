// Package obs holds observability: structured logging, request tracing and the
// live metrics exposition.
//
// It depends on nothing outside the standard library, which is a deliberate
// property of this project -- log/slog covers structured logging, and the
// Prometheus text format is simple enough to write out directly (see metrics.go)
// rather than pulling in a client library for it.
package obs

import (
	"io"
	"log/slog"
	"os"
	"strings"
	"time"
)

// Event names. Kept as constants so a query like `event="order.assigned"` cannot
// silently stop matching because a string was retyped at one call site.
//
// The set is deliberately the ORDER LIFECYCLE, not the optimizer's evaluations.
// Pending orders are re-scored on every tick, so decision evaluations run into
// the hundreds of thousands per simulated run, while lifecycle events are about
// five per order. Logging the former would swamp the log and slow the sweep for
// no added insight; the latter is exactly what "trace an order end to end" means.
const (
	EventOrderPlaced    = "order.placed"
	EventOrderAssigned  = "order.assigned"
	EventOrderPicking   = "order.picking"
	EventOrderPickedUp  = "order.picked_up"
	EventOrderDelivered = "order.delivered"
	EventOrderDropped   = "order.dropped"
	EventOrderHeld      = "order.held"

	// EventTourAssigned fires once per multi-drop tour, alongside the per-order
	// events. A tour is the unit a courier actually executes, so "why did this
	// courier ride 14km" is only answerable from a record of the whole tour --
	// three separate order.assigned lines do not say they were one trip.
	EventTourAssigned  = "tour.assigned"
	EventTourCompleted = "tour.completed"

	EventHTTPRequest = "http.request"
	EventServerStart = "server.start"
	EventScenario    = "scenario.reset"

	// EventRouteFallback fires when the configured routing backend fails for one
	// leg and the courier is given a straight-line hop instead, so it is not
	// stranded mid-run. Without this event that fallback is silent: the map keeps
	// rendering, just with a straight line, and nothing else distinguishes it from
	// the analytic backend actually being selected.
	EventRouteFallback = "route.fallback"
)

// Attribute keys, same reasoning as the event names. OrderID is the correlation
// key: every lifecycle event carries it, so one grep reconstructs an order's
// whole history.
const (
	KeyEvent     = "event"
	KeyOrderID   = "orderId"
	KeyCourierID = "courierId"
	KeyBranchID  = "branchId"
	KeyPolicy    = "policy"
	KeyRequestID = "requestId"
	KeyActor     = "actor"
	KeyRole      = "role"
	KeySimTime   = "simTime"
	KeyReason    = "reason"
	KeyDuration  = "durationMs"
)

// Options configures the logger.
type Options struct {
	Level  slog.Level
	Format string // "json" or "text"
	Out    io.Writer
}

// New builds a logger. JSON is the default because these logs are meant to be
// queried rather than read line by line.
func New(o Options) *slog.Logger {
	if o.Out == nil {
		o.Out = os.Stderr
	}
	h := slog.HandlerOptions{Level: o.Level}
	if strings.EqualFold(o.Format, "text") {
		return slog.New(slog.NewTextHandler(o.Out, &h))
	}
	return slog.New(slog.NewJSONHandler(o.Out, &h))
}

// Discard returns a logger that drops everything.
//
// This is the default for measurement runs. Logging must not be able to change a
// measured result or slow a sweep, and the cheapest guarantee of that is a
// logger that does no work at all.
func Discard() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError + 1}))
}

// SimTime formats a simulated timestamp for logging.
//
// Every lifecycle event carries this alongside slog's own wall-clock stamp,
// because the two are unrelated: at 300x speed a run covers eight simulated
// hours in ninety real seconds, so the wall-clock time on a log line says
// nothing about when the event happened in the scenario.
func SimTime(t time.Time) slog.Attr {
	return slog.String(KeySimTime, t.Format(time.RFC3339))
}
