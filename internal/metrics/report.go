// Package metrics turns a finished scenario into the numbers a policy is judged
// on, and prints two of them side by side.
//
// This package is the point of the project. An optimizer whose effect is not
// measured is an assertion, and the comparison below is what turns "this should
// be better" into "this is better by 17 points of on-time rate on the same 500
// orders".
package metrics

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"marketpaket/internal/domain"
)

// Provenance records how the numbers were produced.
//
// It travels with every report and is printed above every table. A figure from
// a hand-tuned traffic model over approximate coordinates is not the same claim
// as a measured one, and the report must never let the two be confused.
type Provenance struct {
	RouteProvider string `json:"routeProvider"`
	TrafficModel  string `json:"trafficModel"`
	// TrafficMeasured is false for a hand-tuned/parametric model (analytic,
	// OSRM -- neither carries real congestion data) and true for a live traffic
	// API (Google). Warnings() phrases the caveat differently for each: a
	// parametric model gets "not from a traffic API", which would be
	// self-contradictory to say about a genuine traffic API's own output.
	TrafficMeasured     bool     `json:"trafficMeasured"`
	PlaceholderBranches []string `json:"placeholderBranches,omitempty"`
	SyntheticDemand     bool     `json:"syntheticDemand"`
	SyntheticStock      bool     `json:"syntheticStock"`
}

// Warnings lists every reason a number here must not be quoted as measurement.
func (p Provenance) Warnings() []string {
	var w []string
	if len(p.PlaceholderBranches) > 0 {
		w = append(w, fmt.Sprintf("%d branch location(s) are placeholder coordinates (%s)",
			len(p.PlaceholderBranches), strings.Join(p.PlaceholderBranches, ", ")))
	}
	switch {
	case p.TrafficModel != "" && p.TrafficMeasured:
		// A real API's own caveat is different in kind: not "this is a guess",
		// but "this reflects Google's predictive model for departures beyond the
		// near term, not literal live GPS congestion" -- still not to be quoted
		// as ground truth, for a different reason.
		w = append(w, "travel times use "+p.TrafficModel+
			" -- live for near-term departures, predictive/historical-pattern-based further out")
	case p.TrafficModel != "":
		w = append(w, "travel times come from "+p.TrafficModel+", not from a traffic API")
	}
	if p.SyntheticDemand {
		w = append(w, "order stream and customer locations are synthetic")
	}
	if p.SyntheticStock {
		w = append(w, "branch stock is synthetic, not from an ERP")
	}
	return w
}

// Report is one scenario run under one policy.
type Report struct {
	Policy     string        `json:"policy"`
	Seed       int64         `json:"seed"`
	Start      time.Time     `json:"start"`
	End        time.Time     `json:"end"`
	Elapsed    time.Duration `json:"elapsed"`
	Couriers   int           `json:"couriers"`
	Provenance Provenance    `json:"provenance"`

	Spawned   int `json:"spawned"`
	Delivered int `json:"delivered"`
	Dropped   int `json:"dropped"`
	InFlight  int `json:"inFlight"`
	Pending   int `json:"pending"`

	// DroppedUnservable are orders no branch could ever fulfil -- a catalogue or
	// coverage gap. DroppedTimeout are orders that were servable somewhere and the
	// dispatcher failed to reach. Only the second is the policy's fault, and only
	// the second should move when a policy changes.
	DroppedUnservable int `json:"droppedUnservable"`
	DroppedTimeout    int `json:"droppedTimeout"`

	// ServiceCeiling is the best service rate any policy could reach on this
	// scenario, given the unservable orders. A run at the ceiling is limited by
	// data, not by dispatch, and adding couriers will not help.
	ServiceCeiling float64 `json:"serviceCeiling"`

	OnTime int `json:"onTime"`
	Late   int `json:"late"`

	// OnTimeRate is on-time over DELIVERED orders. On its own it flatters a
	// policy that abandons the orders it would have missed, so it is never
	// reported without OnTimeOfPlaced beside it.
	OnTimeRate float64 `json:"onTimeRate"`

	// OnTimeOfPlaced is on-time over every order the customer placed, counting
	// dropped and undelivered orders as failures. This is the number a customer
	// would recognise, and it is immune to the selection effect above.
	OnTimeOfPlaced float64 `json:"onTimeOfPlaced"`

	ServiceRate float64 `json:"serviceRate"` // delivered / spawned

	MeanDelivery time.Duration `json:"meanDelivery"`
	P50Delivery  time.Duration `json:"p50Delivery"`
	P90Delivery  time.Duration `json:"p90Delivery"`
	MaxDelivery  time.Duration `json:"maxDelivery"`
	MeanLateness time.Duration `json:"meanLateness"` // over late orders only

	TotalKm    float64 `json:"totalKm"`
	KmPerOrder float64 `json:"kmPerOrder"`

	CourierUtilisation float64       `json:"courierUtilisation"`
	MeanQueueWait      time.Duration `json:"meanQueueWait"`
	MeanCourierIdle    time.Duration `json:"meanCourierIdle"`

	OrdersPerBranch map[string]int `json:"ordersPerBranch"`
}

// Source is the read surface a report needs. The simulator's world satisfies it.
type Source interface {
	Orders() []*domain.Order
	Couriers() []*domain.Courier
	Assignment(orderID string) (*domain.Assignment, bool)
	Branches() []domain.Branch
}

// Build computes a report from a finished run.
func Build(policy string, seed int64, start, end time.Time, src Source, prov Provenance) Report {
	r := Report{
		Policy: policy, Seed: seed, Start: start, End: end,
		Elapsed:         end.Sub(start),
		Provenance:      prov,
		OrdersPerBranch: map[string]int{},
	}

	var deliveries []time.Duration
	var lateness []time.Duration
	var queueWaits, courierIdles []time.Duration

	for _, o := range src.Orders() {
		r.Spawned++
		switch o.Status {
		case domain.OrderDelivered:
			r.Delivered++
			d := o.DeliveredAt.Sub(o.PlacedAt)
			deliveries = append(deliveries, d)
			if o.DeliveredAt.After(o.PromiseBy) {
				r.Late++
				lateness = append(lateness, o.DeliveredAt.Sub(o.PromiseBy))
			} else {
				r.OnTime++
			}
			r.OrdersPerBranch[o.BranchID]++
		case domain.OrderDropped:
			r.Dropped++
			if strings.HasPrefix(o.DropReason, "unservable") {
				r.DroppedUnservable++
			} else {
				r.DroppedTimeout++
			}
		case domain.OrderPending:
			r.Pending++
		default:
			r.InFlight++ // assigned, picking or in transit when the clock stopped
			r.OrdersPerBranch[o.BranchID]++
		}

		if a, ok := src.Assignment(o.ID); ok {
			// Queue wait is what the basket spent waiting for a free picker.
			if qw := a.PickingDoneAt.Sub(a.CreatedAt) - a.PickDuration; qw > 0 {
				queueWaits = append(queueWaits, qw)
			}
			if ci := a.CourierWait(); ci > 0 {
				courierIdles = append(courierIdles, ci)
			}
		}
	}

	if r.Delivered > 0 {
		r.OnTimeRate = float64(r.OnTime) / float64(r.Delivered)
	}
	if r.Spawned > 0 {
		r.ServiceRate = float64(r.Delivered) / float64(r.Spawned)
		r.OnTimeOfPlaced = float64(r.OnTime) / float64(r.Spawned)
		r.ServiceCeiling = float64(r.Spawned-r.DroppedUnservable) / float64(r.Spawned)
	}

	r.MeanDelivery, r.P50Delivery, r.P90Delivery, r.MaxDelivery = stats(deliveries)
	r.MeanLateness, _, _, _ = stats(lateness)
	r.MeanQueueWait, _, _, _ = stats(queueWaits)
	r.MeanCourierIdle, _, _, _ = stats(courierIdles)

	var busy time.Duration
	for _, c := range src.Couriers() {
		r.Couriers++
		r.TotalKm += c.DistanceM / 1000
		busy += c.BusyTotal
	}
	if r.Delivered > 0 {
		r.KmPerOrder = r.TotalKm / float64(r.Delivered)
	}
	if r.Couriers > 0 && r.Elapsed > 0 {
		r.CourierUtilisation = float64(busy) / (float64(r.Couriers) * float64(r.Elapsed))
	}
	return r
}

// stats returns mean, p50, p90 and max. An empty input gives zeros rather than a
// misleading default.
func stats(ds []time.Duration) (mean, p50, p90, max time.Duration) {
	if len(ds) == 0 {
		return
	}
	s := make([]time.Duration, len(ds))
	copy(s, ds)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	var total time.Duration
	for _, d := range s {
		total += d
	}
	return total / time.Duration(len(s)), s[pct(len(s), 0.50)], s[pct(len(s), 0.90)], s[len(s)-1]
}

// pct returns the index of the p-th percentile using nearest-rank.
func pct(n int, p float64) int {
	i := int(p * float64(n))
	if i >= n {
		i = n - 1
	}
	if i < 0 {
		i = 0
	}
	return i
}
