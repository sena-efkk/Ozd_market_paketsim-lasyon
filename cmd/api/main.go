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
	mux.HandleFunc("GET /api/couriers", srv.handleCourierRoster)
	mux.HandleFunc("GET /api/courier/{id}", srv.handleCourierDetail)
	mux.HandleFunc("POST /api/courier/{id}/complete", srv.handleCourierComplete)
	mux.HandleFunc("POST /api/courier/{id}/confirm-pickup", srv.handleCourierConfirmPickup)
	mux.HandleFunc("POST /api/courier/{id}/break/start", srv.handleCourierStartBreak)
	mux.HandleFunc("POST /api/courier/{id}/break/end", srv.handleCourierEndBreak)
	mux.HandleFunc("POST /api/courier/{id}/location", srv.handleCourierLocation)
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

	// GPS is this courier's most recent REAL device fix (see sim.GPSPoint),
	// nil until that courier's own phone has posted at least one. Deliberately
	// separate from Leg: Leg is the model's belief about where the courier is,
	// GPS is a real device reporting where it actually is -- the dashboard
	// draws both so the two can be told apart, which is the entire point of
	// this field existing.
	GPS *sim.GPSPoint `json:"gps,omitempty"`
	// GPSTrail is that same courier's last few real fixes, oldest first, so
	// the dashboard can draw a short breadcrumb behind the live marker instead
	// of a dot that silently teleports between polls.
	GPSTrail []sim.GPSPoint `json:"gpsTrail,omitempty"`

	// GPSDeviationM is the great-circle distance between GPS.Pos (the real
	// device fix) and Courier.Loc (what the simulation currently believes),
	// in meters. Nil until a fix has arrived. This is the actual operational
	// payoff of collecting GPS at all -- not a nicer-looking dot, but an early
	// signal that a courier is stuck, detouring, or badly delayed, visible
	// before it turns into a late delivery.
	GPSDeviationM *float64 `json:"gpsDeviationM,omitempty"`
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
		if gp, ok := sc.World.LatestGPS(c.ID); ok {
			cv.GPS = &gp
			cv.GPSTrail = sc.World.GPSTrail(c.ID)
			d := domain.HaversineM(c.Loc, gp.Pos)
			cv.GPSDeviationM = &d
		}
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

// itemView is one basket line resolved to a human-readable name -- Order.Lines
// only carries a SKU code, and a courier reading a delivery brief needs "1
// Litre Süt", not "SKU-1003". Resolved server-side from inventory.Provider,
// which already holds the name (see internal/inventory's existing Name()
// method, used the same way for the optimizer's own rejection messages).
type itemView struct {
	SKU      string `json:"sku"`
	Name     string `json:"name"`
	Qty      int    `json:"qty"`
	Category string `json:"category"`
}

// coldWarningFor turns a real, already-computed signal (domain.Order.ColdTier,
// derived from the basket's own SKU categories) into the plain-language
// handling instruction a courier app would show -- not a new fact, just a
// readable phrasing of one that already existed.
func coldWarningFor(tier domain.ColdTier) string {
	switch tier {
	case domain.ColdFrozen:
		return "❄️ Donuk ürün var — buz torbasına / termal çantada taşıyın."
	case domain.ColdChilled:
		return "🧊 Soğuk ürün var — termal çantada taşıyın."
	default:
		return ""
	}
}

// estimateBagCount is a plain packing heuristic -- roughly one bag per 10
// units, plus one dedicated insulated bag whenever the basket has any
// cold-chain item, never fewer than one. It is an ESTIMATE surfaced as one:
// this project has no real warehouse packing record to draw from, unlike
// ColdWarning above, which comes from a real, already-computed signal.
func estimateBagCount(items []itemView, tier domain.ColdTier) int {
	var qty int
	for _, it := range items {
		qty += it.Qty
	}
	bags := (qty + 9) / 10
	if bags < 1 {
		bags = 1
	}
	if tier != domain.ColdNone {
		bags++
	}
	return bags
}

// courierOrderDetail is one order on the courier panel's own list -- the full
// order plus everything Order itself only carries as an id or a code: the
// branch name, resolved item names, and a plain-language cold-chain handling
// warning. The courier panel is a scoped view (this courier's own job, nothing
// else in the world), so it needs enough detail to stand alone; the main
// dashboard already has the branch list to cross-reference against and
// doesn't need this.
type courierOrderDetail struct {
	*domain.Order
	BranchName string     `json:"branchName,omitempty"`
	Items      []itemView `json:"items"`

	// ColdWarning is a plain-language handling instruction derived from
	// Order.ColdTier() -- a real signal already computed from the basket's own
	// contents (see domain.Order.ColdTier), not invented for this panel. Empty
	// for an all-ambient basket.
	ColdWarning string `json:"coldWarning,omitempty"`

	// BagCount is a packing ESTIMATE (see estimateBagCount), not a real
	// warehouse packing record -- this project has none. Always labelled
	// "tahmini" (estimated) on the panel for exactly that reason.
	BagCount int `json:"bagCount"`

	// Decision is the dispatch engine's own audit record for why THIS order
	// went to this branch/courier -- the same Decision the manager dashboard's
	// "Son Kararlar" feed already renders, surfaced here per-order instead of
	// as a scrolling feed. Nil if the order was never actually assigned by the
	// dispatcher (e.g. it is still pending).
	Decision *domain.Decision `json:"decision,omitempty"`
}

// courierDetailPayload is the courier-facing panel's entire poll response: this
// courier, their live leg, their full tour manifest, and the order detail for
// every stop on it -- scoped to one courier rather than the whole world, which
// is what makes GET /api/courier/{id} a fundamentally different endpoint from
// GET /api/state rather than a filtered view of it.
type courierDetailPayload struct {
	Now time.Time `json:"now"`

	Courier *domain.Courier      `json:"courier"`
	Leg     *sim.LegProgress     `json:"leg,omitempty"`
	Tour    *tourView            `json:"tour,omitempty"`
	Orders  []courierOrderDetail `json:"orders"`

	// CanComplete says whether "Teslim Ettim" is a real action right now --
	// the courier page uses it to enable/disable the button, and
	// handleCourierComplete enforces the same rule server-side, so a stale
	// client can never trigger something the current state disallows.
	CanComplete bool `json:"canComplete"`

	// CanConfirmPickup is the same idea for the OTHER end of a trip: whether
	// "Siparişleri Aldım, Yola Çıkıyorum" is a real action right now. False
	// both when the courier isn't at a branch at all and when it is but
	// picking genuinely isn't finished yet -- PickupReadyAt tells the panel
	// which case it is, so it can show a countdown instead of just a greyed
	// out button with no explanation.
	CanConfirmPickup bool       `json:"canConfirmPickup"`
	PickupReadyAt    *time.Time `json:"pickupReadyAt,omitempty"`

	// CanStartBreak/CanEndBreak gate the panel's "Molaya Çık" / "Molayı Bitir"
	// buttons the same way: true only when Runner.StartBreak/EndBreak would
	// actually succeed right now (idle, respectively on_break).
	CanStartBreak bool `json:"canStartBreak"`
	CanEndBreak   bool `json:"canEndBreak"`

	Provenance metrics.Provenance `json:"provenance"`
}

func (s *server) buildCourierDetail(id string) (courierDetailPayload, bool) {
	sc := s.scenario()
	c, ok := sc.World.Courier(id)
	if !ok {
		return courierDetailPayload{}, false
	}
	now := sc.Clock.Now()

	var leg *sim.LegProgress
	if lp, ok := sc.Runner.CourierLeg(id, now); ok {
		leg = &lp
	}
	tv := tourViewFor(sc, c)

	var orderIDs []string
	switch {
	case tv != nil:
		for _, st := range tv.Stops {
			orderIDs = append(orderIDs, st.OrderID)
		}
	case c.AssignmentID != "":
		orderIDs = []string{c.AssignmentID}
	}
	orders := make([]courierOrderDetail, 0, len(orderIDs))
	for _, oid := range orderIDs {
		o, ok := sc.World.Order(oid)
		if !ok {
			continue
		}
		name := ""
		if b, ok := sc.World.Branch(o.BranchID); ok {
			name = b.Name
		}
		items := make([]itemView, len(o.Lines))
		for i, l := range o.Lines {
			items[i] = itemView{
				SKU: l.SKU, Name: sc.Engine.Stock.Name(l.SKU),
				Qty: l.Qty, Category: string(l.Category),
			}
		}
		var dec *domain.Decision
		if d, ok := sc.World.Decision(oid); ok {
			dec = d
		}
		orders = append(orders, courierOrderDetail{
			Order: o, BranchName: name, Items: items,
			ColdWarning: coldWarningFor(o.ColdTier()),
			BagCount:    estimateBagCount(items, o.ColdTier()),
			Decision:    dec,
		})
	}

	var pickupReadyAt *time.Time
	canConfirmPickup := false
	if c.State == domain.CourierAtBranch {
		if a, ok := sc.World.Assignment(c.AssignmentID); ok {
			t := a.PickingDoneAt
			pickupReadyAt = &t
			canConfirmPickup = !now.Before(a.PickingDoneAt)
		}
	}

	return courierDetailPayload{
		Now:              now,
		Courier:          c,
		Leg:              leg,
		Tour:             tv,
		Orders:           orders,
		CanComplete:      c.State == domain.CourierToCustomer || c.State == domain.CourierAtCustomer,
		CanConfirmPickup: canConfirmPickup,
		PickupReadyAt:    pickupReadyAt,
		CanStartBreak:    c.State == domain.CourierIdle,
		CanEndBreak:      c.State == domain.CourierOnBreak,
		Provenance:       sc.Prov,
	}, true
}

// handleCourierRoster is deliberately the ONLY thing the courier panel is
// allowed to learn about anyone other than itself: a bare list of ids to
// populate the "which courier am I" picker that stands in for real login (see
// courier.html). It must never grow branch names, KPIs, other couriers'
// states, or anything else from the manager dashboard's world -- a courier's
// screen is supposed to know its own job, not the operation.
func (s *server) handleCourierRoster(w http.ResponseWriter, r *http.Request) {
	sc := s.scenario()
	cs := sc.World.Couriers()
	ids := make([]string, len(cs))
	for i, c := range cs {
		ids[i] = c.ID
	}
	writeJSON(w, http.StatusOK, ids)
}

func (s *server) handleCourierDetail(w http.ResponseWriter, r *http.Request) {
	payload, ok := s.buildCourierDetail(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Sprintf("unknown courier %q", r.PathValue("id")))
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *server) handleCourierConfirmPickup(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sc := s.scenario()
	now := sc.Clock.Now()
	if err := sc.Runner.ConfirmPickup(id, now); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.metrics.Counter("api_courier_confirmations_total",
		"Deliveries/pickups confirmed by the courier panel's own actions.",
		map[string]string{"action": "pickup"})
	s.log.Info("courier confirmed pickup",
		obs.KeyEvent, "api.courier_confirmed_pickup",
		obs.KeyCourierID, id,
		obs.KeyRequestID, obs.RequestID(r.Context()),
		obs.SimTime(now),
	)
	payload, ok := s.buildCourierDetail(id)
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Sprintf("unknown courier %q", id))
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *server) handleCourierStartBreak(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sc := s.scenario()
	now := sc.Clock.Now()
	if err := sc.Runner.StartBreak(id, now); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.log.Info("courier started a break",
		obs.KeyEvent, "api.courier_break_started",
		obs.KeyCourierID, id,
		obs.KeyRequestID, obs.RequestID(r.Context()),
		obs.SimTime(now),
	)
	payload, ok := s.buildCourierDetail(id)
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Sprintf("unknown courier %q", id))
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *server) handleCourierEndBreak(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sc := s.scenario()
	now := sc.Clock.Now()
	if err := sc.Runner.EndBreak(id, now); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.log.Info("courier ended a break",
		obs.KeyEvent, "api.courier_break_ended",
		obs.KeyCourierID, id,
		obs.KeyRequestID, obs.RequestID(r.Context()),
		obs.SimTime(now),
	)
	payload, ok := s.buildCourierDetail(id)
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Sprintf("unknown courier %q", id))
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

// gpsLocationRequest is the payload a courier's own phone posts every 5s --
// see web/courier.html's initializeCourierGPS. Only what the browser
// Geolocation API actually gives us; no client-asserted identity or state,
// since the courier id already comes from the URL and the world is the only
// source of truth for what that courier is doing.
type gpsLocationRequest struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Speed     float64 `json:"speed"`
}

// handleCourierLocation ingests one real GPS fix from a courier's own phone
// browser. Deliberately the simplest endpoint in this file: decode, stamp
// with both the real and simulation clocks (see sim.GPSPoint), store. Unlike
// the action endpoints above it does no state validation against the
// courier's current dispatch state -- a stray or late fix here cannot corrupt
// the simulation, since it never touches domain.Courier, so there is nothing
// to protect by rejecting it.
func (s *server) handleCourierLocation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sc := s.scenario()
	if _, ok := sc.World.Courier(id); !ok {
		writeError(w, http.StatusNotFound, fmt.Sprintf("unknown courier %q", id))
		return
	}
	var req gpsLocationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	sc.World.AddGPS(id, sim.GPSPoint{
		Pos:      domain.Point{Lat: req.Latitude, Lng: req.Longitude},
		SpeedMPS: req.Speed,
		RealTime: time.Now(),
		SimTime:  sc.Clock.Now(),
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleCourierComplete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sc := s.scenario()
	now := sc.Clock.Now()
	if err := sc.Runner.CompleteCurrentStop(id, now); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.metrics.Counter("api_courier_confirmations_total",
		"Deliveries/pickups confirmed by the courier panel's own actions.",
		map[string]string{"action": "delivery"})
	s.log.Info("courier confirmed delivery",
		obs.KeyEvent, "api.courier_confirmed",
		obs.KeyCourierID, id,
		obs.KeyRequestID, obs.RequestID(r.Context()),
		obs.SimTime(now),
	)
	payload, ok := s.buildCourierDetail(id)
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Sprintf("unknown courier %q", id))
		return
	}
	writeJSON(w, http.StatusOK, payload)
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

	// FleetMix, when non-empty, replaces Couriers with an explicit
	// heterogeneous fleet -- same "-fleet-mix" string format as cmd/sim
	// (see sim.ParseFleetMix), e.g. "van:4:60,moto:8:15:3". Empty (the
	// default) keeps today's homogeneous fleet.
	FleetMix string `json:"fleetMix,omitempty"`

	// Slots turns on the company's fixed daily delivery windows (see
	// sim.DefaultSlots). False (the default) keeps today's plain
	// now+promise offset.
	Slots bool `json:"slots,omitempty"`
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
	if req.FleetMix != "" {
		mix, err := sim.ParseFleetMix(req.FleetMix, cfg.CourierKmh)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		cfg.FleetMix = mix
	}
	if req.Slots {
		cfg.Slots = sim.DefaultSlots()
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
		"fleetMix", req.FleetMix,
		"slots", req.Slots,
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
