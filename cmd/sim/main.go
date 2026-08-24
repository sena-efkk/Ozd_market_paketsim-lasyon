// Command sim runs one dispatch scenario headlessly, or compares two policies on
// an identical order stream.
//
// This is the primary deliverable. It needs no database, no map tiles and no
// network: a scenario is fully determined by its seed, so a result can be
// reproduced anywhere by anyone with the same command line.
//
//	go run ./cmd/sim -policy greedy  -seed 42 -out greedy.json
//	go run ./cmd/sim -policy batched -seed 42 -out batched.json
//	go run ./cmd/sim -compare greedy.json,batched.json
//
//	go run ./cmd/sim -ab            # run both and compare in one shot
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"marketpaket/internal/metrics"
	"marketpaket/internal/obs"
	"marketpaket/internal/optimizer"
	"marketpaket/internal/sim"
)

func main() {
	def := sim.DefaultConfig()

	var (
		seed      = flag.Int64("seed", def.Seed, "random seed; fixes the entire order stream")
		policy    = flag.String("policy", def.Policy, "dispatch policy: greedy or batched")
		hours     = flag.Float64("hours", def.Hours, "simulated hours to run")
		startHour = flag.Int("start", def.Start.Hour(), "hour of day to start (0-23)")
		couriers  = flag.Int("couriers", def.Couriers, "fleet size")
		rate      = flag.Float64("rate", def.OrdersPerHour, "base orders per hour, before the hourly demand profile")
		promise   = flag.Duration("promise", def.Promise, "SLA offered at order time")
		window    = flag.Duration("window", def.BatchWindow, "batching window (batched policy only)")
		dataDir   = flag.String("data", def.DataDir, "directory holding branches.json, skus.json, demand_zones.json")
		out       = flag.String("out", "", "write the report as JSON to this file")
		compare   = flag.String("compare", "", "compare two report JSON files: base.json,alt.json")
		ab        = flag.Bool("ab", false, "run greedy and batched on the same seed and compare")
		sweep     = flag.String("sweep", "", "comma-separated fleet sizes to sweep both policies over, e.g. 8,12,16,20,24")
		verbose   = flag.Bool("v", false, "print sample decision explanations")
		route     = flag.String("route", def.RouteProvider, "routing backend: analytic (default, no network), osrm, or google (needs GOOGLE_MAPS_API_KEY env var -- never pass a key on the command line, "+
			"it ends up in shell history and process listings)")
		osrmURL  = flag.String("osrm-url", def.OSRMBaseURL, "osrm-routed base URL, used when -route=osrm")
		coldFroz = flag.Duration("coldfrozen", 0, "max delivery-leg time for frozen baskets (0 = no limit). "+
			"Measured from pickup, not from order placement.")
		coldChil = flag.Duration("coldchilled", 0, "max delivery-leg time for chilled baskets (0 = no limit)")
		logLevel = flag.String("log", "off", "order lifecycle logging: off|info|debug. "+
			"Off by default -- a measurement run must not be slowed or altered by logging, "+
			"and a sweep would emit thousands of lines per fleet size.")
	)
	flag.Parse()

	if *compare != "" {
		if err := runCompare(*compare); err != nil {
			fail(err)
		}
		return
	}

	cfg := def
	cfg.Seed = *seed
	cfg.Hours = *hours
	cfg.Couriers = *couriers
	cfg.OrdersPerHour = *rate
	cfg.Promise = *promise
	cfg.BatchWindow = *window
	cfg.DataDir = *dataDir
	cfg.Start = time.Date(def.Start.Year(), def.Start.Month(), def.Start.Day(),
		*startHour, 0, 0, 0, def.Start.Location())
	logger, err := lifecycleLogger(*logLevel)
	if err != nil {
		fail(err)
	}
	cfg.Logger = logger
	cfg.ColdChain = optimizer.ColdChainLimits{Chilled: *coldChil, Frozen: *coldFroz}
	cfg.RouteProvider = *route
	cfg.OSRMBaseURL = *osrmURL

	if *sweep != "" {
		if err := runSweep(cfg, *sweep, *out); err != nil {
			fail(err)
		}
		return
	}

	if *ab {
		if err := runAB(cfg, *verbose); err != nil {
			fail(err)
		}
		return
	}

	cfg.Policy = *policy
	rep, sc, err := runOne(cfg)
	if err != nil {
		fail(err)
	}
	printProvenance(rep.Provenance)
	fmt.Print(rep.Render())
	fmt.Printf("\n%s\n", sc.Cache)
	if b, ok := sc.Policy.(*optimizer.Batched); ok {
		rounds, deferred := b.Stats()
		fmt.Printf("batch rounds      %d (%d orders deferred by the size cap)\n", rounds, deferred)
	}
	if *verbose {
		printDecisions(sc, 5)
	}
	if *out != "" {
		if err := writeJSON(*out, rep); err != nil {
			fail(err)
		}
		fmt.Printf("\nwrote %s\n", *out)
	}
}

// lifecycleLogger builds the order-lifecycle logger. Lifecycle events go to
// stderr so they stay separate from the report on stdout, which keeps
// `-out report.json` and shell redirection usable while logging is on.
func lifecycleLogger(level string) (*slog.Logger, error) {
	switch strings.ToLower(level) {
	case "off", "":
		return nil, nil // sim.NewScenario installs a discarding logger
	case "info":
		return obs.New(obs.Options{Level: slog.LevelInfo, Out: os.Stderr}), nil
	case "debug":
		return obs.New(obs.Options{Level: slog.LevelDebug, Out: os.Stderr}), nil
	}
	return nil, fmt.Errorf("-log: unknown level %q (want off, info or debug)", level)
}

func runOne(cfg sim.Config) (metrics.Report, *sim.Scenario, error) {
	sc, err := sim.NewScenario(cfg)
	if err != nil {
		return metrics.Report{}, nil, err
	}
	return sc.Run(), sc, nil
}

// runAB is the headline command: both policies, same seed, same order stream.
func runAB(cfg sim.Config, verbose bool) error {
	base := cfg
	base.Policy = "greedy"
	baseRep, baseSc, err := runOne(base)
	if err != nil {
		return err
	}

	alt := cfg
	alt.Policy = "batched"
	altRep, altSc, err := runOne(alt)
	if err != nil {
		return err
	}

	printProvenance(baseRep.Provenance)
	table, err := metrics.Compare(baseRep, altRep)
	if err != nil {
		return err
	}
	fmt.Print(table)

	if verbose {
		fmt.Println("\n--- greedy decisions ---")
		printDecisions(baseSc, 3)
		fmt.Println("\n--- batched decisions ---")
		printDecisions(altSc, 3)
	}
	return nil
}

// runSweep measures both policies at several fleet sizes. One command, because
// the crossover is the actual finding and a finding that takes eight manual
// invocations to reproduce will not be reproduced.
func runSweep(cfg sim.Config, spec, out string) error {
	sizes, err := parseSizes(spec)
	if err != nil {
		return err
	}

	sw := metrics.Sweep{BasePolicy: "greedy", AltPolicy: "batched", Seed: cfg.Seed}
	for _, n := range sizes {
		base := cfg
		base.Policy, base.Couriers = "greedy", n
		baseRep, _, err := runOne(base)
		if err != nil {
			return err
		}
		alt := cfg
		alt.Policy, alt.Couriers = "batched", n
		altRep, _, err := runOne(alt)
		if err != nil {
			return err
		}
		if baseRep.Spawned != altRep.Spawned {
			return fmt.Errorf("fleet size %d: %d orders vs %d on the same seed; the scenarios differ",
				n, baseRep.Spawned, altRep.Spawned)
		}
		sw.Rows = append(sw.Rows, metrics.SweepRow{Couriers: n, Base: baseRep, Alt: altRep})
		sw.Orders = baseRep.Spawned
		sw.Provenance = baseRep.Provenance
		sw.AltPolicy = altRep.Policy
	}

	fmt.Print(sw.Render())
	if out != "" {
		b, err := json.MarshalIndent(sw, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(out, append(b, '\n'), 0o644); err != nil {
			return err
		}
		fmt.Printf("\nwrote %s\n", out)
	}
	return nil
}

func parseSizes(spec string) ([]int, error) {
	var out []int
	for _, f := range strings.Split(spec, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		n, err := strconv.Atoi(f)
		if err != nil {
			return nil, fmt.Errorf("-sweep: %q is not a fleet size", f)
		}
		if n <= 0 {
			return nil, fmt.Errorf("-sweep: fleet size must be positive, got %d", n)
		}
		out = append(out, n)
	}
	if len(out) < 2 {
		return nil, fmt.Errorf("-sweep needs at least two fleet sizes to find a crossover")
	}
	sort.Ints(out)
	return out, nil
}

func runCompare(spec string) error {
	parts := strings.Split(spec, ",")
	if len(parts) != 2 {
		return fmt.Errorf("-compare wants exactly two files separated by a comma, got %q", spec)
	}
	base, err := readReport(strings.TrimSpace(parts[0]))
	if err != nil {
		return err
	}
	alt, err := readReport(strings.TrimSpace(parts[1]))
	if err != nil {
		return err
	}
	table, err := metrics.Compare(base, alt)
	if err != nil {
		return err
	}
	fmt.Print(table)
	return nil
}

// printProvenance puts the caveats above the numbers, never below them.
func printProvenance(p metrics.Provenance) {
	w := p.Warnings()
	if len(w) == 0 {
		return
	}
	fmt.Println("These figures are MODEL OUTPUT, not measurement:")
	for _, s := range w {
		fmt.Printf("  ! %s\n", s)
	}
	fmt.Println()
}

func printDecisions(sc *sim.Scenario, n int) {
	for _, d := range sc.World.RecentDecisions(n) {
		fmt.Printf("\n%s @ %s\n  %s\n", d.OrderID, d.DecidedAt.Format("15:04:05"), d.Summary)
		if d.Chosen == nil {
			continue
		}
		for _, t := range d.Chosen.Terms {
			if t.Contribution == 0 {
				continue
			}
			fmt.Printf("    %-18s %8.0f  %s\n", t.Name, t.Contribution, t.Note)
		}
	}
}

func writeJSON(path string, rep metrics.Report) error {
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func readReport(path string) (metrics.Report, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return metrics.Report{}, err
	}
	var r metrics.Report
	if err := json.Unmarshal(b, &r); err != nil {
		return metrics.Report{}, fmt.Errorf("parse %s: %w", path, err)
	}
	return r, nil
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "sim: %v\n", err)
	os.Exit(1)
}
