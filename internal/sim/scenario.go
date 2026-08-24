package sim

import (
	"fmt"
	"log/slog"
	"math/rand"
	"time"

	"marketpaket/internal/domain"
	"marketpaket/internal/inventory"
	"marketpaket/internal/metrics"
	"marketpaket/internal/optimizer"
	"marketpaket/internal/routing"
	"marketpaket/internal/store"
)

// Config is everything that defines a scenario. Two Configs that differ only in
// Policy must produce the identical order stream and starting fleet -- that is
// the whole basis of the comparison.
type Config struct {
	Seed          int64
	DataDir       string
	Policy        string // "greedy" or "batched"
	Couriers      int
	OrdersPerHour float64
	Promise       time.Duration
	Start         time.Time
	Hours         float64
	BatchWindow   time.Duration
	Tick          time.Duration
	ShiftHours    float64
	CourierKmh    float64

	// ColdChain caps the delivery leg for temperature-sensitive baskets. Zero
	// disables it, which is the default: enabling it changes which candidates are
	// feasible and therefore every measured number.
	ColdChain optimizer.ColdChainLimits

	// Tours bounds multi-drop bundling. Only the "bundled" policy reads it; the
	// zero value disables bundling, so Greedy and Batched are unaffected by it
	// existing at all.
	Tours optimizer.TourLimits

	// RouteProvider selects the routing backend: "analytic" (default, no network)
	// or "osrm" (real road geometry from a self-hosted osrm-routed). Changing it
	// changes every distance and duration in the system, so it defaults to the
	// zero-infrastructure option rather than silently requiring Docker.
	RouteProvider string
	OSRMBaseURL   string

	// Logger receives order lifecycle events. Nil means no logging, which is the
	// default for measurement runs: logging must never be able to change a
	// measured result or slow a sweep.
	Logger *slog.Logger
}

// DefaultConfig is a loaded evening scenario: it starts before the 17:00-19:30
// peak so demand, traffic and picker saturation compound, which is the window
// where dispatch policy actually matters.
func DefaultConfig() Config {
	return Config{
		Seed:          42,
		DataDir:       "data",
		Policy:        "greedy",
		Couriers:      12,
		OrdersPerHour: 30,
		Promise:       45 * time.Minute,
		Start:         time.Date(2026, 8, 24, 16, 0, 0, 0, domain.TR),
		Hours:         6,
		BatchWindow:   optimizer.DefaultBatchWindow,
		Tick:          DefaultTick,
		ShiftHours:    8,
		CourierKmh:    routing.DefaultSpeedKmh,
		RouteProvider: "analytic",
		OSRMBaseURL:   "http://localhost:5000",
	}
}

// Scenario is a wired, runnable world.
type Scenario struct {
	Cfg    Config
	Clock  *Virtual
	World  *World
	Runner *Runner
	Engine *optimizer.Engine
	Policy optimizer.Policy
	Cache  *routing.Cache
	Seed   *store.Seed
	Prov   metrics.Provenance
}

// NewScenario loads the seed data and wires every component.
func NewScenario(cfg Config) (*Scenario, error) {
	if cfg.Tick <= 0 {
		cfg.Tick = DefaultTick
	}
	if cfg.Couriers <= 0 {
		return nil, fmt.Errorf("scenario: need at least one courier, got %d", cfg.Couriers)
	}
	if cfg.Hours <= 0 {
		return nil, fmt.Errorf("scenario: hours must be positive, got %g", cfg.Hours)
	}

	sd, err := store.LoadSeed(cfg.DataDir)
	if err != nil {
		return nil, err
	}

	// Three independent streams derived from one seed. Keeping stock generation
	// off the demand stream means changing the catalogue cannot silently
	// reshuffle the order stream, which would break the comparison in a way
	// nothing would catch. rndFlavor is separate for the same reason: it only
	// ever feeds Order's courier-panel-only decorative fields (delivery note,
	// address detail, payment method) -- see Demand.flavor's doc -- and sharing
	// a stream with rndDemand would perturb Dest/Lines/PromiseBy for every
	// order after the first one that draws from it, for a purely cosmetic
	// reason.
	rndStock := rand.New(rand.NewSource(cfg.Seed))
	rndDemand := rand.New(rand.NewSource(cfg.Seed ^ 0x5DEECE66D))
	rndFlavor := rand.New(rand.NewSource(cfg.Seed ^ 0x2545F4914F6CDD1D))

	base, err := newRouteProvider(cfg)
	if err != nil {
		return nil, err
	}
	cache := routing.NewCache(base)

	stock := inventory.NewSynthetic(sd, rndStock)
	eng := optimizer.New(cache, stock)
	eng.ColdChain = cfg.ColdChain

	var pol optimizer.Policy
	switch cfg.Policy {
	case "greedy":
		pol = optimizer.NewGreedy()
	case "batched":
		b := optimizer.NewBatched()
		if cfg.BatchWindow > 0 {
			b.Window = cfg.BatchWindow
		}
		pol = b
	case "bundled":
		// Bundling has to be ON for this policy or it silently degenerates into
		// Batched-with-extra-steps. Limits come from the config when set, so a
		// sweep can vary stop count and handover, and from the measured defaults
		// otherwise.
		if !cfg.Tours.Enabled() {
			eng.Tours = optimizer.DefaultTourLimits()
		} else {
			eng.Tours = cfg.Tours
		}
		b := optimizer.NewBundled()
		if cfg.BatchWindow > 0 {
			b.Window = cfg.BatchWindow
		}
		pol = b
	default:
		return nil, fmt.Errorf("scenario: unknown policy %q (want greedy, batched or bundled)", cfg.Policy)
	}

	clock := NewVirtual(cfg.Start, cfg.Tick)
	world := NewWorld(sd)
	world.SetLogger(cfg.Logger)
	SpawnCouriers(world, cfg.Couriers,
		cfg.Start.Add(time.Duration(cfg.ShiftHours*float64(time.Hour))), cfg.CourierKmh)

	dem := NewDemand(sd, rndDemand, cfg.OrdersPerHour, cfg.Promise)
	dem.SetFlavor(rndFlavor)
	runner := NewRunner(clock, world, eng, pol, dem, cache)

	return &Scenario{
		Cfg: cfg, Clock: clock, World: world, Runner: runner,
		Engine: eng, Policy: pol, Cache: cache, Seed: sd,
		Prov: metrics.Provenance{
			RouteProvider:       cache.Name(),
			TrafficModel:        trafficModelLabel(cfg.RouteProvider),
			TrafficMeasured:     cfg.RouteProvider == "google",
			PlaceholderBranches: sd.PlaceholderBranches,
			SyntheticDemand:     true,
			SyntheticStock:      true,
		},
	}, nil
}

// trafficModelLabel describes where a scenario's travel-time congestion figure
// actually comes from, which differs by backend even though distance/geometry
// does not:
//   - analytic: distance is a haversine*detour guess, and so is the traffic
//     multiplier applied to it.
//   - osrm: distance and geometry are real (a real road network), but OSRM
//     carries no congestion data of its own, so the SAME hand-tuned multiplier
//     table is still what prices traffic.
//   - google: distance is real, and so is the traffic figure -- Google's own
//     measured/predicted congestion ratio for that route and time.
func trafficModelLabel(routeProvider string) string {
	switch routeProvider {
	case "google":
		return "Google's live/predictive traffic ratio (duration vs. staticDuration)"
	case "osrm":
		return "a hand-tuned time-of-day multiplier table (OSRM supplies real road distance/geometry, not live traffic)"
	default:
		return "a hand-tuned time-of-day multiplier table"
	}
}

// newRouteProvider builds the routing backend named by cfg.RouteProvider.
func newRouteProvider(cfg Config) (routing.Provider, error) {
	switch cfg.RouteProvider {
	case "", "analytic":
		a := routing.NewAnalytic()
		a.SpeedKmh = cfg.CourierKmh
		return a, nil
	case "osrm":
		if cfg.OSRMBaseURL == "" {
			return nil, fmt.Errorf("scenario: -route osrm needs an OSRM base URL")
		}
		o := routing.NewOSRM(cfg.OSRMBaseURL)
		o.SpeedKmh = cfg.CourierKmh
		return o, nil
	case "google":
		// The key comes only from the environment (routing.GoogleAPIKeyEnv), never
		// from a Config field -- a struct field would invite someone to set it
		// from a flag or a seed file, either of which is one commit away from
		// leaking it. See internal/routing/google.go for the full reasoning.
		g, err := routing.NewGoogle()
		if err != nil {
			return nil, fmt.Errorf("scenario: %w", err)
		}
		g.SpeedKmh = cfg.CourierKmh
		return g, nil
	default:
		return nil, fmt.Errorf("scenario: unknown route provider %q (want analytic, osrm, or google)", cfg.RouteProvider)
	}
}

// End is when the scenario stops.
func (s *Scenario) End() time.Time {
	return s.Cfg.Start.Add(time.Duration(s.Cfg.Hours * float64(time.Hour)))
}

// Run advances to the end of the window and returns the report.
func (s *Scenario) Run() metrics.Report {
	s.Runner.Run(s.End())
	return s.Report()
}

// Report builds the report for the current state.
func (s *Scenario) Report() metrics.Report {
	return metrics.Build(s.Policy.Name(), s.Cfg.Seed, s.Cfg.Start, s.Clock.Now(), s.World, s.Prov)
}
