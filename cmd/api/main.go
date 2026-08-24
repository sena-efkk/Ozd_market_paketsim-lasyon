// Command api serves the live dashboard: a small HTTP server that runs a
// sim.Scenario in real time (play/pause/speed-controllable), exposes its state
// as JSON for the frontend to poll, and lets the page inject orders by clicking
// the map.
//
// This is a demo/visualisation surface, not the measurement tool -- for that,
// see cmd/sim. Here couriers are given a long (7-day) shift on purpose so a
// live session never runs out of fleet mid-demo; cmd/sim uses a realistic
// 8-hour shift because shift-end genuinely matters for the measured finding.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"math/rand"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"marketpaket/internal/domain"
	"marketpaket/internal/metrics"
	"marketpaket/internal/obs"
	"marketpaket/internal/sim"
)

// liveShiftHours is long enough that a demo session never sees a courier go
// off-shift, which would otherwise permanently bench it mid-demo.
const liveShiftHours = 24 * 7

// googleMapsJSKeyEnv is a Maps JavaScript API key, deliberately a DIFFERENT
// env var from routing.GoogleAPIKeyEnv. That one (GOOGLE_MAPS_API_KEY) is a
// server-side Routes API key that must never leave the Go process. This one is
// handed to the browser on purpose: a Maps JavaScript API key is designed to
// be embedded in client-side code, and Google's own security model for it is
// an HTTP-referrer restriction set in Cloud Console, not secrecy. Using one
// key for both would force a single "application restrictions" setting that
// cannot correctly satisfy both use cases at once -- keep them separate.
const googleMapsJSKeyEnv = "GOOGLE_MAPS_JS_KEY"

// frameInterval is how often the ticking goroutine wakes up. Sim-seconds per
// frame are accumulated fractionally so any speed value (including 1x) advances
// the clock at the right average rate without drift.
const frameInterval = 100 * time.Millisecond

// maxTerminalOrders caps how many finished orders (delivered/dropped) the state
// payload carries, so a long-running demo session has a bounded response size
// instead of an ever-growing order history.
const maxTerminalOrders = 40

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "listen address; the loopback default keeps an "+
		"unauthenticated dashboard off the network")
	webDir := flag.String("web", "web", "static frontend directory")
	dataDir := flag.String("data", "data", "seed data directory")
	logLevel := flag.String("log", "info", "log level: debug|info|warn|error")
	logFormat := flag.String("logformat", "text", "log format: text|json")
	route := flag.String("route", "analytic", "routing backend: analytic (default, no network), osrm, or google (needs GOOGLE_MAPS_API_KEY env var -- never pass a key on the command line, "+
		"it ends up in shell history and process listings)")
	osrmURL := flag.String("osrm-url", "http://localhost:5000", "osrm-routed base URL, used when -route=osrm")
	flag.Parse()

	logger := obs.New(obs.Options{Level: parseLevel(*logLevel), Format: *logFormat})
	slog.SetDefault(logger)

	srv, err := newServer(*dataDir, logger, *route, *osrmURL)
	if err != nil {
		logger.Error("startup failed", "error", err)
		os.Exit(1)
	}
	go srv.loop()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/config", srv.handleConfig)
	mux.HandleFunc("GET /api/state", srv.handleState)
	mux.HandleFunc("POST /api/orders", srv.handleInjectOrder)
	mux.HandleFunc("POST /api/control", srv.handleControl)
	mux.HandleFunc("POST /api/reset", srv.handleReset)
	mux.Handle("GET /metrics", srv.metrics.Handler())
	mux.Handle("/", noCache(http.FileServer(http.Dir(*webDir))))

	handler := obs.RequestLogger(logger, mux)

	logger.Info("server starting",
		obs.KeyEvent, obs.EventServerStart,
		"addr", *addr, "web", *webDir, "data", *dataDir,
		"logLevel", *logLevel, "route", *route,
	)
	if err := http.ListenAndServe(*addr, handler); err != nil {
		logger.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func parseLevel(s string) slog.Level {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// noCache stops the browser holding on to a stale dashboard.
//
// The default FileServer response is cacheable, and during development that
// means editing web/index.html and reloading shows the OLD page -- which reads
// exactly like the fix not working, and cost real debugging time before it was
// spotted. There is nothing to gain from caching a single local HTML file.
func noCache(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, must-revalidate")
		h.ServeHTTP(w, r)
	})
}

// server owns the live scenario. Only loop() ever calls Runner.Tick(); the
// scenario pointer itself is swapped under mu on reset, and HTTP handlers only
// ever touch a scenario's World/Runner.Demand, both of which are safe for
// concurrent access independent of the ticking goroutine.
type server struct {
	dataDir string
	route   string // "analytic" or "osrm", fixed for the process lifetime
	osrmURL string
	log     *slog.Logger
	metrics *obs.Registry

	mu sync.RWMutex
	sc *sim.Scenario

	speed  atomic.Int64 // simulated seconds advanced per real second
	paused atomic.Bool
}

func newServer(dataDir string, log *slog.Logger, route, osrmURL string) (*server, error) {
	s := &server{dataDir: dataDir, route: route, osrmURL: osrmURL, log: log, metrics: obs.NewRegistry()}
	s.speed.Store(30)
	if err := s.reset(liveConfig(dataDir, "greedy", 12, 42)); err != nil {
		return nil, err
	}
	s.registerMetrics()
	return s, nil
}

// liveConfig is sim.DefaultConfig tuned for an indefinite, interactive session
// rather than a fixed measurement window.
func liveConfig(dataDir, policy string, couriers int, seed int64) sim.Config {
	cfg := sim.DefaultConfig()
	cfg.DataDir = dataDir
	cfg.Policy = policy
	cfg.Couriers = couriers
	cfg.Seed = seed
	cfg.ShiftHours = liveShiftHours
	cfg.Hours = 1e6 // irrelevant here: the API drives Tick() directly, never Scenario.Run
	return cfg
}

func (s *server) reset(cfg sim.Config) error {
	cfg.Logger = s.log
	cfg.RouteProvider = s.route
	cfg.OSRMBaseURL = s.osrmURL
	sc, err := sim.NewScenario(cfg)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.sc = sc
	s.mu.Unlock()
	return nil
}

func (s *server) scenario() *sim.Scenario {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.sc
}

// loop advances the live scenario in real time until the process exits.
func (s *server) loop() {
	ticker := time.NewTicker(frameInterval)
	defer ticker.Stop()
	var accum float64
	for range ticker.C {
		if s.paused.Load() {
			continue
		}
		sc := s.scenario()
		accum += float64(s.speed.Load()) * frameInterval.Seconds()
		n := int(accum)
		if n <= 0 {
			continue
		}
		accum -= float64(n)
		for i := 0; i < n; i++ {
			sc.Runner.Tick()
		}
	}
}

// --- JSON view types --------------------------------------------------------

type branchView struct {
	domain.Branch
	QueueDepth  int     `json:"queueDepth"`
	Busy        int     `json:"busy"`
	Utilisation float64 `json:"utilisation"`
}

// stopView is one delivery on a multi-drop tour, from the dashboard's
// perspective: just enough to number it and colour it by state.
type stopView struct {
	OrderID string       `json:"orderId"`
	Dest    domain.Point `json:"dest"`
	Done    bool         `json:"done"`    // already delivered
	Current bool         `json:"current"` // the stop the courier is heading to right now
}

// tourView is a courier's full multi-drop manifest, in delivery order.
type tourView struct {
	ID    string     `json:"id"`
	Stops []stopView `json:"stops"`
}

// courierView is a courier plus its live route, so the dashboard can draw the
// path and a progress readout from a single poll instead of a request per courier.
type courierView struct {
	*domain.Courier
	Leg *sim.LegProgress `json:"leg,omitempty"` // nil when idle, picking, or off shift

	// Tour is the full manifest of a multi-drop trip, nil for everything else --
	// idle, a single-order dispatch, or a tour with only one stop (Bundled
	// dispatches those too, and they draw exactly like Greedy/Batched already
	// do, so there is nothing extra worth sending). Leg above still carries the
	// CURRENT stop's real route geometry; Tour adds the stops around it that
	// Leg alone cannot show.
	Tour *tourView `json:"tour,omitempty"`
}

type statePayload struct {
	Now     time.Time `json:"now"`
	Policy  string    `json:"policy"`
	Playing bool      `json:"playing"`
	Speed   int64     `json:"speed"`
	Seed    int64     `json:"seed"`

	Branches  []branchView       `json:"branches"`
	Couriers  []courierView      `json:"couriers"`
	Orders    []*domain.Order    `json:"orders"`
	Decisions []*domain.Decision `json:"decisions"`

	KPI        metrics.Report     `json:"kpi"`
	Provenance metrics.Provenance `json:"provenance"`
}

func (s *server) buildState() statePayload {
	sc := s.scenario()
	now := sc.Clock.Now()

	branches := sc.World.Branches()
	bvs := make([]branchView, 0, len(branches))
	for _, b := range branches {
		q := sc.World.Queue(b.ID)
		bvs = append(bvs, branchView{
			Branch:      b,
			QueueDepth:  q.Depth(now),
			Busy:        q.Busy(now),
			Utilisation: q.Utilisation(now),
		})
	}

	orders := boundedOrders(sc.World.Orders())

	return statePayload{
		Now: now, Policy: sc.Policy.Name(), Playing: !s.paused.Load(),
		Speed: s.speed.Load(), Seed: sc.Cfg.Seed,
		Branches:   bvs,
		Couriers:   courierViews(sc, now),
		Orders:     orders,
		Decisions:  sc.World.RecentDecisions(10),
		KPI:        sc.Report(),
		Provenance: sc.Prov,
	}
}

// courierViews attaches each courier's live route. Couriers with no leg in
// flight get a nil Leg rather than a zero value, so the client can distinguish
// "standing still" from "at the start of a route".
func courierViews(sc *sim.Scenario, now time.Time) []courierView {
	cs := sc.World.Couriers()
	out := make([]courierView, 0, len(cs))
	for _, c := range cs {
		cv := courierView{Courier: c}
		if lp, ok := sc.Runner.CourierLeg(c.ID, now); ok {
			cv.Leg = &lp
		}
		cv.Tour = tourViewFor(sc, c)
		out = append(out, cv)
	}
	return out
}

// tourViewFor resolves a courier's tour into destinations the dashboard can
// draw, or nil if there is nothing beyond what Leg already shows.
func tourViewFor(sc *sim.Scenario, c *domain.Courier) *tourView {
	if c.TourID == "" {
		return nil
	}
	t, ok := sc.World.Tour(c.TourID)
	if !ok || t.Len() <= 1 {
		return nil
	}
	tv := &tourView{ID: t.ID}
	for i, id := range t.OrderIDs {
		o, ok := sc.World.Order(id)
		if !ok {
			continue // delivered orders age out of boundedOrders eventually, not out of World
		}
		tv.Stops = append(tv.Stops, stopView{
			OrderID: id,
			Dest:    o.Dest,
			Done:    i < t.Stop,
			Current: i == t.Stop,
		})
	}
	return tv
}

// boundedOrders keeps every order still in flight and the most recent finished
// ones, so the payload stays bounded across a long-running live session instead
// of growing with total orders ever placed.
func boundedOrders(all []*domain.Order) []*domain.Order {
	// Non-nil even when empty: a nil slice marshals to JSON null, and
	// `for (const o of orders)` on the frontend throws on null rather than
	// simply iterating zero times.
	active, terminal := []*domain.Order{}, []*domain.Order{}
	for _, o := range all {
		switch o.Status {
		case domain.OrderDelivered, domain.OrderDropped:
			terminal = append(terminal, o)
		default:
			active = append(active, o)
		}
	}
	if len(terminal) > maxTerminalOrders {
		terminal = terminal[len(terminal)-maxTerminalOrders:]
	}
	return append(active, terminal...)
}

// --- handlers ----------------------------------------------------------------

func (s *server) handleState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.buildState())
}

type configPayload struct {
	// GoogleMapsJSKey is empty when GOOGLE_MAPS_JS_KEY is not set, which is the
	// default: the frontend falls back to OpenFreeMap/MapLibre, no key needed.
	GoogleMapsJSKey string `json:"googleMapsJsKey"`
}

func (s *server) handleConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, configPayload{GoogleMapsJSKey: os.Getenv(googleMapsJSKeyEnv)})
}

type injectOrderRequest struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}

func (s *server) handleInjectOrder(w http.ResponseWriter, r *http.Request) {
	var req injectOrderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if req.Lat < -90 || req.Lat > 90 || req.Lng < -180 || req.Lng > 180 {
		writeError(w, http.StatusBadRequest, "lat/lng out of range")
		return
	}

	sc := s.scenario()
	now := sc.Clock.Now()
	order := sc.Runner.Demand.OrderAt(now, domain.Point{Lat: req.Lat, Lng: req.Lng})
	sc.World.AddOrder(order)
	s.metrics.Counter("api_orders_injected_total", "Orders injected through the dashboard.", nil)
	s.log.Info("order injected by hand",
		obs.KeyEvent, "api.order_injected",
		obs.KeyOrderID, order.ID,
		obs.KeyRequestID, obs.RequestID(r.Context()),
		obs.SimTime(now),
	)
	writeJSON(w, http.StatusCreated, order)
}

type controlRequest struct {
	Action string `json:"action"` // "play" | "pause" | "speed"
	Speed  int64  `json:"speed,omitempty"`
}

func (s *server) handleControl(w http.ResponseWriter, r *http.Request) {
	var req controlRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	switch req.Action {
	case "play":
		s.paused.Store(false)
	case "pause":
		s.paused.Store(true)
	case "speed":
		if req.Speed <= 0 || req.Speed > 3600 {
			writeError(w, http.StatusBadRequest, "speed must be in (0, 3600]")
			return
		}
		s.speed.Store(req.Speed)
	default:
		writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown action %q", req.Action))
		return
	}
	s.metrics.Counter("api_control_actions_total", "Play/pause/speed changes.",
		map[string]string{"action": req.Action})
	s.log.Info("simulation control",
		obs.KeyEvent, "api.control",
		obs.KeyRequestID, obs.RequestID(r.Context()),
		"action", req.Action, "speed", s.speed.Load(), "paused", s.paused.Load(),
	)
	writeJSON(w, http.StatusOK, s.buildState())
}

type resetRequest struct {
	Policy        string  `json:"policy"`
	Couriers      int     `json:"couriers"`
	Seed          int64   `json:"seed"`
	OrdersPerHour float64 `json:"ordersPerHour"`
}

func (s *server) handleReset(w http.ResponseWriter, r *http.Request) {
	var req resetRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if req.Policy == "" {
		req.Policy = "greedy"
	}
	if req.Couriers <= 0 {
		req.Couriers = 12
	}
	if req.Seed == 0 {
		req.Seed = rand.Int63n(1_000_000)
	}
	cfg := liveConfig(s.dataDir, req.Policy, req.Couriers, req.Seed)
	if req.OrdersPerHour > 0 {
		cfg.OrdersPerHour = req.OrdersPerHour
	}
	if err := s.reset(cfg); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.paused.Store(false)
	s.metrics.Counter("api_scenario_resets_total", "Scenario restarts.", nil)
	// A reset destroys a running scenario and every number derived from it. It is
	// logged at info with the full new configuration so a surprising metric jump
	// can always be traced back to the restart that caused it.
	s.log.Info("scenario reset",
		obs.KeyEvent, obs.EventScenario,
		obs.KeyRequestID, obs.RequestID(r.Context()),
		obs.KeyPolicy, cfg.Policy,
		"couriers", cfg.Couriers,
		"seed", cfg.Seed,
		"ordersPerHour", cfg.OrdersPerHour,
	)
	writeJSON(w, http.StatusOK, s.buildState())
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
