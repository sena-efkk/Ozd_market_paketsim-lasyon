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
//	go run ./cmd/sim -sweep 6,12,24 -policies greedy,batched,bundled -promise-sweep 45m,90m
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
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
		policy    = flag.String("policy", def.Policy, "dispatch policy: greedy, batched, bundled or vehicle_aware")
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
		coldChil       = flag.Duration("coldchilled", 0, "max delivery-leg time for chilled baskets (0 = no limit)")
		motoDistWeight = flag.Float64("moto-distance-weight", 0, "multiplies the distance penalty for moto "+
			"candidates only, e.g. 3.0 (0 = off, distance priced identically for every vehicle type). "+
			"Only matters with -fleet-mix naming a moto.")
		logLevel = flag.String("log", "off", "order lifecycle logging: off|info|debug. "+
			"Off by default -- a measurement run must not be slowed or altered by logging, "+
			"and a sweep would emit thousands of lines per fleet size.")
		tourStops = flag.Int("stops", 0, "max deliveries per courier trip, for -policy bundled "+
			"(0 = use the measured default of 3)")
		tourHandover = flag.Duration("handover", -1, "doorstep time per delivery, for -policy bundled "+
			"(negative = use the measured default of 2m). Setting it to 0 makes bundling look free "+
			"and will overstate its benefit.")
		sweepPolicies = flag.String("policies", "", "comma-separated policies for -sweep, e.g. greedy,batched,bundled. "+
			"Default (empty) keeps the original two-policy greedy-vs-batched sweep byte-for-byte -- "+
			"this is the regression anchor quoted in the README, and must not change shape by default.")
		sweepPromises = flag.String("promise-sweep", "", "comma-separated SLA promises to run -sweep at, e.g. 45m,90m. "+
			"Default (empty) runs -sweep once at -promise. Bundling's verdict against batched flips sign "+
			"depending on this -- see README, \"verdict SLA'ya bağlı\".")
		slots = flag.Bool("slots", false, "round PromiseBy to the company's fixed daily delivery windows "+
			"(10:00-12:30, 13:00-15:30, 16:00-18:30, 19:00-22:00) instead of a plain now+promise offset. "+
			"Default (false) keeps today's offset behaviour -- this is what every regression anchor was measured against.")
		fleetMix = flag.String("fleet-mix", "", "comma-separated heterogeneous fleet, e.g. \"van:4:60,moto:8:15:3\" "+
			"(vehicleType:count:maxUnits[:maxRangeKm], maxUnits=0 for unconstrained capacity, maxRangeKm omitted/0 "+
			"for unconstrained range -- a HARD eligibility cutoff, not a cost). Replaces -couriers/-courier-kmh. "+
			"Default (empty) keeps today's homogeneous, unconstrained fleet -- this is what every regression anchor was measured against.")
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
	cfg.MotoDistanceMultiplier = *motoDistWeight
	cfg.RouteProvider = *route
	cfg.OSRMBaseURL = *osrmURL
	cfg.Tours = tourLimits(*tourStops, *tourHandover)
	if *slots {
		cfg.Slots = sim.DefaultSlots()
	}
	if *fleetMix != "" {
		mix, err := sim.ParseFleetMix(*fleetMix, cfg.CourierKmh)
		if err != nil {
			fail(err)
		}
		cfg.FleetMix = mix
	}

	if *sweep != "" {
		if err := runSweep(cfg, *sweep, *out, *sweepPolicies, *sweepPromises); err != nil {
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
	if b, ok := sc.Policy.(*optimizer.Bundled); ok {
		printBundledStats(b, rep)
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

// printBundledStats reports what bundling actually did, and every cap that
// bounded it. A run that quietly truncated its candidate set must not read as
// one that considered everything, so the caps are printed even at zero.
func printBundledStats(b *optimizer.Bundled, rep metrics.Report) {
	rounds, tours, tourOrders, bundledOrders, deferredByCap, seedCapped, conflicts := b.Stats()
	fmt.Printf("bundling          %d rounds, %d tours dispatched carrying %d orders\n",
		rounds, tours, tourOrders)
	if tours > 0 {
		fmt.Printf("                  %.2f orders per tour; %d of them (%.0f%%) rode a multi-stop tour\n",
			float64(tourOrders)/float64(tours), bundledOrders, pct(bundledOrders, tourOrders))
	}
	fmt.Printf("                  caps hit: %d deferred by batch size, %d never seeded, %d bundles dropped by overlap\n",
		deferredByCap, seedCapped, conflicts)
}

func pct(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return float64(a) / float64(b) * 100
}

// tourLimits builds the bundling limits from the flags, falling back to the
// measured defaults per field rather than all-or-nothing, so -stops 4 keeps the
// default handover instead of silently zeroing it.
func tourLimits(stops int, handover time.Duration) optimizer.TourLimits {
	t := optimizer.DefaultTourLimits()
	if stops > 0 {
		t.MaxStops = stops
	}
	if handover >= 0 {
		t.Handover = handover
	}
	return t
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

// runSweep measures policies at several fleet sizes, and optionally at several
// SLA promises. One command, because the crossover (and, with -promise-sweep,
// the SLA-dependence) is the actual finding, and a finding that takes eight
// manual invocations to reproduce will not be reproduced.
//
// -policies and -promise-sweep are both opt-in and both default to the exact
// original behaviour: empty -policies keeps the two-policy greedy/batched
// metrics.Sweep untouched (the regression anchor), and empty -promise-sweep
// runs it once at -promise, same as before either flag existed.
func runSweep(cfg sim.Config, spec, out, policiesSpec, promisesSpec string) error {
	sizes, err := parseSizes(spec)
	if err != nil {
		return err
	}
	promises, err := parsePromises(promisesSpec, cfg.Promise)
	if err != nil {
		return err
	}
	policies, err := parsePolicies(policiesSpec)
	if err != nil {
		return err
	}

	for i, pr := range promises {
		if len(promises) > 1 {
			if i > 0 {
				fmt.Println()
			}
			fmt.Printf("=== promise %s ===\n", pr)
		}
		pcfg := cfg
		pcfg.Promise = pr
		outPath := out
		if outPath != "" && len(promises) > 1 {
			outPath = suffixPath(out, pr)
		}
		if len(policies) == 0 {
			err = runClassicSweep(pcfg, sizes, outPath)
		} else {
			err = runMultiSweep(pcfg, sizes, policies, outPath)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// runClassicSweep is the original two-policy (greedy vs batched) sweep,
// unchanged since before -policies existed.
func runClassicSweep(cfg sim.Config, sizes []int, out string) error {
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

// runMultiSweep is the N-policy sweep (typically greedy,batched,bundled). Every
// policy runs on the SAME seed and promise, so the order stream is identical
// across all of them -- the same guarantee runClassicSweep enforces for its
// pair, generalised to however many policies were named.
func runMultiSweep(cfg sim.Config, sizes []int, policies []string, out string) error {
	ms := metrics.MultiSweep{Policies: policies, Seed: cfg.Seed, Promise: cfg.Promise}
	for _, n := range sizes {
		row := metrics.MultiSweepRow{Couriers: n}
		firstSpawned := -1
		for i, p := range policies {
			pc := cfg
			pc.Policy, pc.Couriers = p, n
			rep, _, err := runOne(pc)
			if err != nil {
				return err
			}
			if i == 0 {
				firstSpawned = rep.Spawned
				ms.Provenance = rep.Provenance
			} else if rep.Spawned != firstSpawned {
				return fmt.Errorf("fleet size %d: policy %s spawned %d orders, %s spawned %d; the scenarios differ",
					n, p, rep.Spawned, policies[0], firstSpawned)
			}
			row.Reports = append(row.Reports, rep)
		}
		ms.Orders = firstSpawned
		ms.Rows = append(ms.Rows, row)
	}

	fmt.Print(ms.Render())
	if out != "" {
		b, err := json.MarshalIndent(ms, "", "  ")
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

// parsePolicies parses -policies. Empty means "use the classic two-policy
// sweep", signalled by a nil slice -- distinct from an explicit list.
func parsePolicies(spec string) ([]string, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, nil
	}
	var out []string
	for _, p := range strings.Split(spec, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		switch p {
		case "greedy", "batched", "bundled", "vehicle_aware":
			out = append(out, p)
		default:
			return nil, fmt.Errorf("-policies: unknown policy %q (want greedy, batched, bundled or vehicle_aware)", p)
		}
	}
	if len(out) < 2 {
		return nil, fmt.Errorf("-policies needs at least two policies to compare")
	}
	return out, nil
}

// parsePromises parses -promise-sweep. Empty means "just the one -promise
// value", so the sweep loop always has at least one iteration.
func parsePromises(spec string, def time.Duration) ([]time.Duration, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return []time.Duration{def}, nil
	}
	var out []time.Duration
	for _, p := range strings.Split(spec, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		d, err := time.ParseDuration(p)
		if err != nil {
			return nil, fmt.Errorf("-promise-sweep: %q is not a duration: %w", p, err)
		}
		if d <= 0 {
			return nil, fmt.Errorf("-promise-sweep: promise must be positive, got %s", d)
		}
		out = append(out, d)
	}
	if len(out) == 0 {
		return []time.Duration{def}, nil
	}
	return out, nil
}

// suffixPath inserts a promise value before a file extension, so sweeping
// several promises with -out set does not have each one overwrite the last.
func suffixPath(path string, d time.Duration) string {
	ext := filepath.Ext(path)
	base := strings.TrimSuffix(path, ext)
	return fmt.Sprintf("%s.%s%s", base, d, ext)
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
