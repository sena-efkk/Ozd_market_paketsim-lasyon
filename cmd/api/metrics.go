package main

import (
	"marketpaket/internal/obs"
)

// registerMetrics wires the live scenario into the exposition endpoint.
//
// Everything here is a GAUGE read at scrape time, not a counter pushed as events
// happen. That is deliberate: the dashboard can reset the scenario, and a
// counter that survived a reset would report a total spanning two different
// simulations. Reading from the live scenario means a scrape always describes the
// scenario currently running, and the only counters kept are the ones that are
// genuinely process-lifetime facts (HTTP calls, resets).
func (s *server) registerMetrics() {
	s.metrics.AddCollector(func() []obs.Sample {
		sc := s.scenario()
		now := sc.Clock.Now()
		rep := sc.Report()

		g := func(name, help string, v float64, labels map[string]string) obs.Sample {
			return obs.Sample{Name: name, Help: help, Type: "gauge", Labels: labels, Value: v}
		}

		out := []obs.Sample{
			g("dispatch_orders_placed", "Orders placed in the current scenario.",
				float64(rep.Spawned), nil),
			g("dispatch_orders_delivered", "Orders delivered in the current scenario.",
				float64(rep.Delivered), nil),
			g("dispatch_orders_in_flight", "Orders assigned but not yet delivered.",
				float64(rep.InFlight), nil),
			g("dispatch_orders_pending", "Orders awaiting assignment.",
				float64(rep.Pending), nil),

			// Split by cause: only the timeout series is something a dispatch
			// change can move. Reporting one total invites blaming the policy for
			// a catalogue or coverage gap it cannot influence.
			g("dispatch_orders_dropped", "Orders abandoned, by cause.",
				float64(rep.DroppedTimeout), map[string]string{"reason": "dispatch_timeout"}),
			g("dispatch_orders_dropped", "Orders abandoned, by cause.",
				float64(rep.DroppedUnservable), map[string]string{"reason": "unservable"}),

			// Placed-basis first: it is the honest headline, immune to a policy
			// flattering itself by abandoning the orders it would have missed.
			g("dispatch_on_time_ratio", "On-time deliveries over all orders placed.",
				rep.OnTimeOfPlaced, map[string]string{"basis": "placed"}),
			g("dispatch_on_time_ratio", "On-time deliveries over all orders placed.",
				rep.OnTimeRate, map[string]string{"basis": "delivered"}),

			g("dispatch_service_ratio", "Delivered over placed.", rep.ServiceRate, nil),
			g("dispatch_service_ceiling_ratio",
				"Best service ratio any policy could reach, given unservable orders.",
				rep.ServiceCeiling, nil),

			g("dispatch_delivery_seconds", "Delivery time from order to doorstep.",
				rep.MeanDelivery.Seconds(), map[string]string{"stat": "mean"}),
			g("dispatch_delivery_seconds", "Delivery time from order to doorstep.",
				rep.P50Delivery.Seconds(), map[string]string{"stat": "p50"}),
			g("dispatch_delivery_seconds", "Delivery time from order to doorstep.",
				rep.P90Delivery.Seconds(), map[string]string{"stat": "p90"}),

			g("dispatch_courier_utilisation", "Fraction of fleet-time spent carrying orders.",
				rep.CourierUtilisation, nil),
			g("dispatch_couriers", "Fleet size.", float64(rep.Couriers), nil),
			g("dispatch_picking_queue_wait_seconds",
				"Mean time a basket waits for a free picker.", rep.MeanQueueWait.Seconds(), nil),
			g("dispatch_courier_idle_seconds",
				"Mean time a courier waits at a branch for picking.", rep.MeanCourierIdle.Seconds(), nil),

			// Simulated clock, exported because a wall-clock scrape timestamp says
			// nothing about where a 300x run has reached.
			g("dispatch_sim_time_seconds", "Simulated clock as a Unix timestamp.",
				float64(now.Unix()), nil),
			g("dispatch_running", "1 when the simulation is advancing, 0 when paused.",
				boolGauge(!s.paused.Load()), nil),
			g("dispatch_speed_ratio", "Simulated seconds advanced per real second.",
				float64(s.speed.Load()), nil),
		}

		// Per-branch load: the series that shows congestion building before the
		// on-time ratio has moved.
		for _, b := range sc.World.Branches() {
			q := sc.World.Queue(b.ID)
			lbl := map[string]string{"branch": b.ID, "name": b.Name}
			out = append(out,
				g("dispatch_branch_pickers_busy", "Pickers currently occupied.",
					float64(q.Busy(now)), lbl),
				g("dispatch_branch_pickers_total", "Picker capacity.",
					float64(b.Pickers), lbl),
				g("dispatch_branch_queue_depth", "Baskets waiting beyond available pickers.",
					float64(q.Depth(now)), lbl),
				g("dispatch_branch_utilisation", "Fraction of pickers occupied.",
					q.Utilisation(now), lbl),
			)
		}

		// Orders fulfilled per branch, which is how a load-balancing change shows
		// up as a shift in distribution rather than a single number.
		for id, n := range rep.OrdersPerBranch {
			out = append(out, g("dispatch_branch_orders", "Orders fulfilled by this branch.",
				float64(n), map[string]string{"branch": id}))
		}
		return out
	})
}

func boolGauge(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
