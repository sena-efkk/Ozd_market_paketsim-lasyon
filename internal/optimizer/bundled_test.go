package optimizer

import (
	"fmt"
	"testing"
	"time"

	"marketpaket/internal/domain"
)

// --- test dispatcher --------------------------------------------------------

// fakeDispatch records what a policy committed and enforces the invariants the
// real World enforces, so a policy bug surfaces here rather than in a
// simulation run where it would look like a metrics oddity.
type fakeDispatch struct {
	branches []BranchState
	couriers []*domain.Courier

	committedTours  []*domain.Tour
	committedSingle []domain.Assignment
	assignedOrders  map[string]string // orderID -> courierID
	busyCouriers    map[string]bool
	decisions       []domain.Decision
	errs            []error
}

func newFakeDispatch(branches []BranchState, couriers []*domain.Courier) *fakeDispatch {
	return &fakeDispatch{
		branches: branches, couriers: couriers,
		assignedOrders: map[string]string{},
		busyCouriers:   map[string]bool{},
	}
}

func (f *fakeDispatch) Branches() []BranchState { return f.branches }

func (f *fakeDispatch) AvailableCouriers(_ time.Time) []*domain.Courier {
	var out []*domain.Courier
	for _, c := range f.couriers {
		if !f.busyCouriers[c.ID] {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeDispatch) Commit(a domain.Assignment, pickDur time.Duration, now time.Time) error {
	if prev, dup := f.assignedOrders[a.OrderID]; dup {
		err := fmt.Errorf("order %s already assigned to %s", a.OrderID, prev)
		f.errs = append(f.errs, err)
		return err
	}
	f.assignedOrders[a.OrderID] = a.CourierID
	f.busyCouriers[a.CourierID] = true
	f.committedSingle = append(f.committedSingle, a)
	return nil
}

func (f *fakeDispatch) CommitTour(t *domain.Tour, as []domain.Assignment, pickDur time.Duration, now time.Time) error {
	if len(as) != t.Len() {
		err := fmt.Errorf("tour %s: %d stops but %d assignments", t.ID, t.Len(), len(as))
		f.errs = append(f.errs, err)
		return err
	}
	if f.busyCouriers[t.CourierID] {
		err := fmt.Errorf("courier %s already busy", t.CourierID)
		f.errs = append(f.errs, err)
		return err
	}
	for _, a := range as {
		if prev, dup := f.assignedOrders[a.OrderID]; dup {
			err := fmt.Errorf("order %s already assigned to %s", a.OrderID, prev)
			f.errs = append(f.errs, err)
			return err
		}
	}
	for _, a := range as {
		f.assignedOrders[a.OrderID] = a.CourierID
	}
	f.busyCouriers[t.CourierID] = true
	f.committedTours = append(f.committedTours, t)
	return nil
}

func (f *fakeDispatch) RecordDecision(d domain.Decision) { f.decisions = append(f.decisions, d) }

// multiStopTours is how many committed tours carry more than one order.
func (f *fakeDispatch) multiStopTours() int {
	n := 0
	for _, t := range f.committedTours {
		if t.Len() > 1 {
			n++
		}
	}
	return n
}

// --- fixtures ---------------------------------------------------------------

// clusteredOrders places n orders tightly together, so geometry never blocks
// bundling and a test measures only the policy's decision.
func clusteredOrders(t *testing.T, base domain.Point, n int, placed time.Time) []*domain.Order {
	t.Helper()
	out := make([]*domain.Order, 0, n)
	for i := 0; i < n; i++ {
		o := order(fmt.Sprintf("O-%02d", i), eastOf(base, 3+float64(i)*0.05), placed,
			120*time.Minute, domain.CatAmbient)
		out = append(out, &o)
	}
	return out
}

func couriersAt(t *testing.T, loc domain.Point, n int, shiftEnd time.Time) []*domain.Courier {
	t.Helper()
	out := make([]*domain.Courier, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, &domain.Courier{
			ID: fmt.Sprintf("C-%02d", i), Loc: loc, State: domain.CourierIdle,
			ShiftEnd: shiftEnd, HomeBranchID: "BR-01", SpeedKmh: 20,
		})
	}
	return out
}

// runBundledRound drives one solved round. The policy skips its first Tick to
// start the window, so two ticks a window apart are needed to make it act.
func runBundledRound(t *testing.T, b *Bundled, eng *Engine, d Dispatcher,
	pending []*domain.Order, now time.Time) int {
	t.Helper()
	b.Tick(eng, d, pending, now)
	return b.Tick(eng, d, pending, now.Add(b.Window))
}

// --- tests ------------------------------------------------------------------

// The self-calibration guarantee. With a spare courier for every order nothing
// is deferred, so the deferral credit is zero and bundling must not happen:
// serving each customer alone is genuinely better for them. A policy that
// bundled here would be trading customer wait for capacity it does not need.
func TestBundledDoesNotBundleWhenFleetKeepsUp(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	bs := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	eng := tourEngine(t, DefaultTourLimits())

	pending := clusteredOrders(t, bs.Branch.Loc, 4, now)
	couriers := couriersAt(t, bs.Branch.Loc, 8, now.Add(8*time.Hour)) // more couriers than orders
	d := newFakeDispatch([]BranchState{bs}, couriers)

	b := NewBundled()
	assigned := runBundledRound(t, b, eng, d, pending, now)

	if assigned != len(pending) {
		t.Errorf("assigned %d of %d orders", assigned, len(pending))
	}
	if got := d.multiStopTours(); got != 0 {
		t.Errorf("%d multi-stop tours dispatched with a surplus fleet; expected none", got)
	}
	if _, _, _, bundled, _, _, _ := b.Stats(); bundled != 0 {
		t.Errorf("Stats reports %d bundled orders, want 0", bundled)
	}
}

// The other half of the same guarantee: with a real backlog the credit rises and
// bundling must actually happen, or the whole policy is inert.
func TestBundledBundlesUnderBacklog(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	bs := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	eng := tourEngine(t, DefaultTourLimits())

	pending := clusteredOrders(t, bs.Branch.Loc, 12, now)
	couriers := couriersAt(t, bs.Branch.Loc, 2, now.Add(8*time.Hour)) // 6x backlog
	d := newFakeDispatch([]BranchState{bs}, couriers)

	b := NewBundled()
	assigned := runBundledRound(t, b, eng, d, pending, now)

	if d.multiStopTours() == 0 {
		t.Fatalf("no multi-stop tour under a 6x backlog; bundling is inert. assigned=%d tours=%d",
			assigned, len(d.committedTours))
	}
	// Two couriers, three stops each at most: more than two orders must be moved.
	if assigned <= len(couriers) {
		t.Errorf("assigned %d orders with %d couriers; bundling gained nothing",
			assigned, len(couriers))
	}
}

// The set-packing guarantee, and the reason the conflict counter exists.
// Hungarian returns a matching over overlapping rows, so two chosen bundles can
// contain the same order. Committing both would hand one basket to two couriers.
func TestBundledNeverAssignsAnOrderTwice(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	bs := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	eng := tourEngine(t, DefaultTourLimits())

	// Heavy overlap by construction: every order is within radius of every
	// other, so nearly every bundle shares orders with several others.
	pending := clusteredOrders(t, bs.Branch.Loc, 15, now)
	couriers := couriersAt(t, bs.Branch.Loc, 5, now.Add(8*time.Hour))
	d := newFakeDispatch([]BranchState{bs}, couriers)

	b := NewBundled()
	runBundledRound(t, b, eng, d, pending, now)

	if len(d.errs) > 0 {
		t.Fatalf("dispatcher rejected a commit, so an invariant was breached: %v", d.errs)
	}

	seen := map[string]string{}
	for _, tr := range d.committedTours {
		for _, id := range tr.OrderIDs {
			if prev, dup := seen[id]; dup {
				t.Fatalf("order %s is on tour %s and tour %s", id, prev, tr.ID)
			}
			seen[id] = tr.ID
		}
	}

	usedCouriers := map[string]bool{}
	for _, tr := range d.committedTours {
		if usedCouriers[tr.CourierID] {
			t.Fatalf("courier %s was given two tours in one round", tr.CourierID)
		}
		usedCouriers[tr.CourierID] = true
	}
}

// Bundling must never be forced: a singleton row always exists, so if serving
// one order alone is cheaper the matrix can choose it.
func TestBundledGeneratesSingletonsAlongsideBundles(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	bs := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	eng := tourEngine(t, DefaultTourLimits())

	pending := clusteredOrders(t, bs.Branch.Loc, 5, now)
	b := NewBundled()
	cands := b.generate(eng, pending, []BranchState{bs}, now)

	singles, multi := 0, 0
	for _, c := range cands {
		if len(c.orders) == 1 {
			singles++
		} else {
			multi++
		}
	}
	if singles != len(pending) {
		t.Errorf("got %d singleton candidates for %d orders, want one each", singles, len(pending))
	}
	if multi == 0 {
		t.Error("no multi-order candidates generated for tightly clustered orders")
	}
}

// Destinations beyond the radius must never share a tour: past a couple of km
// the measured distance saving stops covering the extra wait.
func TestBundledRespectsRadius(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	bs := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	eng := tourEngine(t, DefaultTourLimits())

	// 10km apart, far outside the 1.5km default radius.
	a := order("A", eastOf(bs.Branch.Loc, 5), now, 240*time.Minute, domain.CatAmbient)
	z := order("Z", eastOf(bs.Branch.Loc, -5), now, 240*time.Minute, domain.CatAmbient)
	pending := []*domain.Order{&a, &z}

	b := NewBundled()
	for _, c := range b.generate(eng, pending, []BranchState{bs}, now) {
		if len(c.orders) > 1 {
			t.Fatalf("bundled two destinations 10km apart under a %.0fm radius", b.RadiusM)
		}
	}
}

// Orders promised to different delivery windows must never share a tour, even
// when geography would otherwise allow it -- see the same-slot check in
// generate(). This is what keeps bundling safe once Demand.Slots rounds
// PromiseBy to a fixed window (internal/sim/demand.go's nextSlotEnd): without
// it, two nearby orders in different windows could be bundled and one of them
// would arrive far outside its promised window.
func TestBundledNeverMixesDifferentSlots(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	bs := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	eng := tourEngine(t, DefaultTourLimits())

	// Same neighbourhood, well inside the radius -- but two different promise
	// windows, as if drawn from two different fixed delivery slots.
	a := order("A", eastOf(bs.Branch.Loc, 0.1), now, 60*time.Minute, domain.CatAmbient)
	z := order("Z", eastOf(bs.Branch.Loc, 0.15), now, 180*time.Minute, domain.CatAmbient)
	pending := []*domain.Order{&a, &z}

	b := NewBundled()
	b.RequireSameSlot = true // what NewScenario sets whenever Demand.Slots is configured
	for _, c := range b.generate(eng, pending, []BranchState{bs}, now) {
		if len(c.orders) > 1 {
			t.Fatalf("bundled two orders with different PromiseBy (%v vs %v) into one tour",
				a.PromiseBy, z.PromiseBy)
		}
	}
}

// Without RequireSameSlot (today's default, and every scenario that does not
// configure Demand.Slots), two orders with different PromiseBy must still be
// free to bundle -- PromiseBy is normally continuous and per-order, so
// requiring equality unconditionally would collapse bundling to
// singletons-only. This is the regression the bug above actually was.
func TestBundledIgnoresPromiseByWithoutRequireSameSlot(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	bs := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	eng := tourEngine(t, DefaultTourLimits())

	a := order("A", eastOf(bs.Branch.Loc, 0.1), now, 60*time.Minute, domain.CatAmbient)
	z := order("Z", eastOf(bs.Branch.Loc, 0.15), now, 180*time.Minute, domain.CatAmbient)
	pending := []*domain.Order{&a, &z}

	b := NewBundled() // RequireSameSlot left at its zero value (false)
	multi := false
	for _, c := range b.generate(eng, pending, []BranchState{bs}, now) {
		if len(c.orders) > 1 {
			multi = true
		}
	}
	if !multi {
		t.Fatal("two nearby orders with different PromiseBy were never bundled together, " +
			"even with RequireSameSlot off -- bundling has silently collapsed to singletons-only")
	}
}

// Candidate generation must dedupe: A seeded with B and B seeded with A are the
// same tour, and scoring it twice would double its weight in the matrix.
func TestBundledDedupesEquivalentBundles(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	bs := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	eng := tourEngine(t, DefaultTourLimits())

	pending := clusteredOrders(t, bs.Branch.Loc, 4, now)
	b := NewBundled()
	cands := b.generate(eng, pending, []BranchState{bs}, now)

	seen := map[string]bool{}
	for _, c := range cands {
		if seen[c.key] {
			t.Fatalf("duplicate candidate %s", c.key)
		}
		seen[c.key] = true
	}
}

// Tour ids come from a per-policy counter, not a clock or random source: two
// runs of the same scenario must produce identical ids or the A/B comparison
// stops being reproducible.
func TestBundledTourIDsAreDeterministic(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)

	run := func() []string {
		bs := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
		eng := tourEngine(t, DefaultTourLimits())
		pending := clusteredOrders(t, bs.Branch.Loc, 10, now)
		couriers := couriersAt(t, bs.Branch.Loc, 3, now.Add(8*time.Hour))
		d := newFakeDispatch([]BranchState{bs}, couriers)
		runBundledRound(t, NewBundled(), eng, d, pending, now)

		var out []string
		for _, tr := range d.committedTours {
			out = append(out, fmt.Sprintf("%s:%s:%v", tr.ID, tr.CourierID, tr.OrderIDs))
		}
		return out
	}

	a, bb := run(), run()
	if len(a) == 0 {
		t.Fatal("no tours committed, so determinism is untested")
	}
	if len(a) != len(bb) {
		t.Fatalf("two identical rounds committed %d and %d tours", len(a), len(bb))
	}
	for i := range a {
		if a[i] != bb[i] {
			t.Fatalf("tour %d differs between identical runs:\n  %s\n  %s", i, a[i], bb[i])
		}
	}
}

// Every order in a round must end up with an audit record, assigned or not.
// Without that the dashboard shows an unexplained gap, which is the specific
// failure the Decision type exists to prevent.
func TestBundledExplainsEveryOrderInTheRound(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	bs := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	eng := tourEngine(t, DefaultTourLimits())

	pending := clusteredOrders(t, bs.Branch.Loc, 10, now)
	couriers := couriersAt(t, bs.Branch.Loc, 2, now.Add(8*time.Hour))
	d := newFakeDispatch([]BranchState{bs}, couriers)

	runBundledRound(t, NewBundled(), eng, d, pending, now)

	explained := map[string]bool{}
	for _, dec := range d.decisions {
		if dec.Summary == "" {
			t.Errorf("decision for %s has an empty summary", dec.OrderID)
		}
		explained[dec.OrderID] = true
	}
	for _, o := range pending {
		if !explained[o.ID] {
			t.Errorf("order %s got no decision record", o.ID)
		}
	}
}

// The seed cap must be reported, not silent. A round that truncated its
// candidate set has not considered everything, and a stats line reading zero
// while orders were dropped would be a false claim of coverage.
func TestBundledReportsSeedCapTruncation(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	bs := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	eng := tourEngine(t, DefaultTourLimits())

	pending := clusteredOrders(t, bs.Branch.Loc, 12, now)
	b := NewBundled()
	b.MaxSeeds = 5

	b.generate(eng, pending, []BranchState{bs}, now)

	_, _, _, _, _, seedCapped, _ := b.Stats()
	if want := len(pending) - b.MaxSeeds; seedCapped != want {
		t.Errorf("seedCapped = %d, want %d", seedCapped, want)
	}
}

// An order past the seed cap must still get its own singleton row. Without
// this, an order that never got to anchor a bundle AND fell outside every
// seed's radius would get zero candidates -- indistinguishable from genuine
// infeasibility in explainUnplaced, even though it is trivially servable alone.
func TestBundledGivesEveryOrderASingletonEvenPastTheSeedCap(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	bs := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	eng := tourEngine(t, DefaultTourLimits())

	// Two tight clusters far apart, so an order in the second cluster is
	// outside the radius of every order in the first -- and every order in the
	// first cluster if MaxSeeds keeps the cap there.
	near := clusteredOrders(t, eastOf(bs.Branch.Loc, 0), 6, now)
	far := clusteredOrders(t, eastOf(bs.Branch.Loc, 30), 1, now)
	// clusteredOrders always ids from O-00, so re-id the far one to avoid a
	// collision with the near cluster.
	far[0].ID = "FAR-00"
	pending := append(near, far...)

	b := NewBundled()
	b.MaxSeeds = 3 // fewer than len(near): FAR never gets a chance to seed

	cands := b.generate(eng, pending, []BranchState{bs}, now)

	found := false
	for _, c := range cands {
		if len(c.orders) == 1 && c.orders[0].ID == "FAR-00" {
			found = true
		}
	}
	if !found {
		t.Fatal("the order beyond the seed cap and outside every seed's radius got no singleton candidate at all")
	}
}

// The credit is what decides how aggressively the policy bundles, so its shape
// is pinned: exactly zero at or below fleet parity, rising with backlog,
// bounded by PressureCap.
func TestDeferralCreditShape(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, domain.TR)
	bs := tourBranch(t, domain.Point{Lat: 40.20, Lng: 29.00})
	eng := tourEngine(t, DefaultTourLimits())
	pending := clusteredOrders(t, bs.Branch.Loc, 6, now)
	couriers := couriersAt(t, bs.Branch.Loc, 4, now.Add(8*time.Hour))

	b := NewBundled()
	cands := b.generate(eng, pending, []BranchState{bs}, now)
	plans := make([][]TourPlan, len(cands))
	for i, cd := range cands {
		plans[i] = make([]TourPlan, len(couriers))
		for j, c := range couriers {
			plans[i][j] = eng.ScoreTour(derefOrders(cd.orders), cd.branch, c, now)
		}
	}

	if got := b.deferralCredit(cands, plans, 4, 8); got != 0 {
		t.Errorf("credit = %.1f with a surplus fleet, want exactly 0", got)
	}
	if got := b.deferralCredit(cands, plans, 8, 8); got != 0 {
		t.Errorf("credit = %.1f at fleet parity, want exactly 0", got)
	}

	low := b.deferralCredit(cands, plans, 16, 8)  // pressure 1
	high := b.deferralCredit(cands, plans, 24, 8) // pressure 2
	if low <= 0 {
		t.Errorf("credit = %.1f at 2x backlog, want positive", low)
	}
	if high <= low {
		t.Errorf("credit did not rise with backlog: %.1f then %.1f", low, high)
	}

	// PressureCap bounds it: 10x and 100x backlog must price the same.
	capped := b.deferralCredit(cands, plans, 80, 8)
	way := b.deferralCredit(cands, plans, 800, 8)
	if capped != way {
		t.Errorf("credit is unbounded: %.1f at 10x vs %.1f at 100x backlog", capped, way)
	}
}
