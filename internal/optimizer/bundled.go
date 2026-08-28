package optimizer

import (
	"fmt"
	"sort"
	"time"

	"marketpaket/internal/domain"
)

// DefaultBundleRadiusM is how close two destinations must be to be worth
// putting on one tour.
//
// Measured rather than guessed. Bundling three stops 200m apart cuts delivery
// distance 65% while raising cost per order 8%; at 4km apart the saving falls to
// 52% but cost per order rises 74%, which is no longer a trade worth making.
// 1500m sits inside the range where the geometry still pays.
const DefaultBundleRadiusM = 1500

// DefaultMaxBundleSeeds caps how many pending orders start a bundle in one
// round. Bundle generation is O(seeds x branches x MaxStops), so this is what
// keeps a saturated round bounded -- and truncation is reported, never silent.
const DefaultMaxBundleSeeds = 40

// DefaultPressureCap bounds the deferral credit (see deferralCredit). Three
// rounds of backlog is already a fleet in deep trouble; past that the credit
// stops growing rather than letting one pathological round bundle at any cost.
const DefaultPressureCap = 3.0

// Bundled batches like Batched, but a courier may carry several baskets from one
// branch and deliver them in an optimised sequence.
//
// It is a THIRD policy rather than a change to Batched, deliberately: the
// measured Greedy-vs-Batched finding stays exactly as published, and this is
// compared against both on the same seed.
//
// What it trades is not what it looks like. Bundling makes customers wait
// LONGER -- the second and third customer on a tour wait through every earlier
// ride and handover. What it buys is fleet capacity: the same three orders cost
// roughly a third of the delivery distance and one courier-trip instead of
// three. So it can only pay off when couriers, not customer patience, are the
// binding constraint, and the deferral credit below is what makes the policy
// aware of which regime it is in.
type Bundled struct {
	Window       time.Duration
	MaxBatch     int
	KeepRejected int

	// RadiusM bounds how far apart two destinations may be to share a tour.
	RadiusM float64

	// MaxSeeds caps bundle generation per round.
	MaxSeeds int

	// PressureCap bounds the deferral credit multiplier.
	PressureCap float64

	// RequireSameSlot, when true, refuses to bundle two orders with different
	// PromiseBy values -- see the same-slot check in generate(). Off by
	// default (NewBundled's zero value) because PromiseBy is normally a
	// continuous, arrival-time-derived deadline: two orders placed moments
	// apart essentially never share the exact same PromiseBy, so comparing it
	// unconditionally would reject almost every neighbour and silently
	// collapse bundling to singletons-only. It is meaningful, and should be
	// turned on, precisely when Demand.Slots is configured -- PromiseBy is
	// then a rounded, shared slot end (see nextSlotEnd), and equality really
	// does mean "same delivery window". NewScenario wires this to
	// len(cfg.Slots) > 0.
	RequireSameSlot bool

	lastRun    time.Time
	rounds     int
	deferred   int // orders rolled over by the MaxBatch cap
	seedCapped int // orders that never got to seed a bundle, by MaxSeeds
	conflicts  int // bundles the matrix chose but set-packing had to drop
	tours      int
	tourOrders int // every order committed on a tour, singletons included
	bundled    int // only orders on a tour with more than one stop
	nextTourID int
}

func NewBundled() *Bundled {
	return &Bundled{
		Window:       DefaultBatchWindow,
		MaxBatch:     DefaultMaxBatch,
		KeepRejected: DefaultKeepRejected,
		RadiusM:      DefaultBundleRadiusM,
		MaxSeeds:     DefaultMaxBundleSeeds,
		PressureCap:  DefaultPressureCap,
	}
}

func (b *Bundled) Name() string { return fmt.Sprintf("bundled(%s)", b.Window) }

// Stats reports what the policy did and, importantly, what it could not do.
// Every cap that bounded coverage is counted, so a run can never claim full
// consideration while having quietly truncated.
func (b *Bundled) Stats() (rounds, tours, tourOrders, bundledOrders, deferredByCap, seedCapped, conflictsDropped int) {
	return b.rounds, b.tours, b.tourOrders, b.bundled, b.deferred, b.seedCapped, b.conflicts
}

// bundle is one candidate: a set of orders to be picked at one branch.
type bundle struct {
	branch BranchState
	orders []*domain.Order
	key    string
}

func (b *Bundled) Tick(eng *Engine, d Dispatcher, pending []*domain.Order, now time.Time) int {
	if b.lastRun.IsZero() {
		b.lastRun = now
		return 0
	}
	if now.Sub(b.lastRun) < b.Window {
		return 0
	}
	b.lastRun = now
	if len(pending) == 0 {
		return 0
	}
	b.rounds++

	couriers := d.AvailableCouriers(now)
	if len(couriers) == 0 {
		for _, o := range pending {
			d.RecordDecision(noCourierDecision(*o, b.Name(), now))
		}
		return 0
	}
	branches := d.Branches()

	batch := pending
	if b.MaxBatch > 0 && len(batch) > b.MaxBatch {
		b.deferred += len(batch) - b.MaxBatch
		batch = batch[:b.MaxBatch]
	}

	cands := b.generate(eng, batch, branches, now)
	if len(cands) == 0 {
		for _, o := range batch {
			d.RecordDecision(noCourierDecision(*o, b.Name(), now))
		}
		return 0
	}

	// --- score every candidate against every courier ------------------------
	plans := make([][]TourPlan, len(cands))
	for i, cd := range cands {
		orders := derefOrders(cd.orders)
		plans[i] = make([]TourPlan, len(couriers))
		for j, c := range couriers {
			plans[i][j] = eng.ScoreTour(orders, cd.branch, c, now)
		}
	}

	credit := b.deferralCredit(cands, plans, len(batch), len(couriers))

	// --- the matrix ---------------------------------------------------------
	//
	// Row value is tour total MINUS a credit for each order the row covers.
	//
	// Without the credit this is unusable, and in a way that would look like it
	// worked. A three-stop tour costs about three times a single order because
	// it serves three customers, so a matrix of raw totals always prefers
	// singletons and bundling would be enabled while never happening. The credit
	// is the algebraic equivalent of charging every order left unassigned this
	// round: minimising sum(tourCost) + sum(deferred penalty) over a fixed
	// pending set is the same as minimising sum(tourCost - k*credit), up to a
	// constant. See deferralCredit for where the number comes from.
	cost := make([][]float64, len(cands))
	for i := range cands {
		cost[i] = make([]float64, len(couriers))
		for j := range couriers {
			if !plans[i][j].Feasible() {
				cost[i][j] = Infeasible
				continue
			}
			cost[i][j] = plans[i][j].Cost.Total - float64(len(cands[i].orders))*credit
		}
	}

	rowCol := Assign(cost)

	// --- set packing --------------------------------------------------------
	//
	// Hungarian produces a MATCHING, not a set partition: two chosen rows can
	// both contain the same order, and committing both would assign one basket
	// to two couriers. Overlapping rows are resolved by taking them cheapest
	// first and skipping any whose orders are already claimed. That is a
	// heuristic on top of an exact matching, and it is counted (conflicts) so
	// the gap is visible rather than assumed away.
	type pick struct {
		row, col int
		adjusted float64
	}
	var picks []pick
	for i, j := range rowCol {
		if j < 0 || !plans[i][j].Feasible() {
			continue
		}
		picks = append(picks, pick{i, j, cost[i][j]})
	}
	sort.SliceStable(picks, func(x, y int) bool {
		if picks[x].adjusted != picks[y].adjusted {
			return picks[x].adjusted < picks[y].adjusted
		}
		return cands[picks[x].row].key < cands[picks[y].row].key
	})

	claimedOrders := map[string]bool{}
	claimedCouriers := map[string]bool{}
	assigned := 0

	for _, p := range picks {
		cd := cands[p.row]
		c := couriers[p.col]

		if claimedCouriers[c.ID] {
			b.conflicts++
			continue
		}
		overlap := false
		for _, o := range cd.orders {
			if claimedOrders[o.ID] {
				overlap = true
				break
			}
		}
		if overlap {
			b.conflicts++
			continue
		}

		// The matrix was built on the state at the top of the round. Committing an
		// earlier tour adds to a branch queue and can push a later one over a hard
		// constraint, so re-check feasibility (not optimality) before committing.
		fresh := eng.ScoreTour(derefOrders(cd.orders), cd.branch, c, now)
		if !fresh.Feasible() {
			b.recordDeferred(d, cd, fresh, now)
			continue
		}

		if err := b.commit(d, cd, fresh, c, now); err != nil {
			continue
		}
		for _, o := range cd.orders {
			claimedOrders[o.ID] = true
		}
		claimedCouriers[c.ID] = true
		assigned += len(cd.orders)
	}

	// Everything the round could not place gets an audit record, same as Batched.
	for _, o := range batch {
		if !claimedOrders[o.ID] {
			d.RecordDecision(b.explainUnplaced(*o, cands, plans, couriers, now))
		}
	}
	return assigned
}

// deferralCredit prices leaving one order for the next round.
//
// It is derived from the round's own state rather than being a tuned constant,
// which matters because this single number decides how aggressively the policy
// bundles, and a hand-picked value would be the easiest possible way to make
// the measurement flatter itself.
//
// Two observations give it:
//
//  1. Deferring an order costs roughly what serving it costs, once the fleet is
//     behind. An order that waits has to be served eventually anyway, and if the
//     backlog outlives its promise it is dropped outright -- worse than any tour.
//     So the unit is the mean cost of serving one order alone, taken from the
//     singleton rows this round already scored.
//  2. How much that unit applies depends on backlog. With a spare courier per
//     pending order, nothing is deferred and the credit must be zero, or the
//     policy would bundle when it has no reason to. With r rounds of orders
//     queued ahead, an order waits about r rounds.
//
// Hence credit = meanSingletonCost x clamp(pending/couriers - 1, 0, PressureCap).
// At parity it is exactly zero, which makes Bundled degrade to per-order
// dispatch precisely when that is the right answer.
func (b *Bundled) deferralCredit(cands []bundle, plans [][]TourPlan, pending, couriers int) float64 {
	pressure := float64(pending)/float64(couriers) - 1
	if pressure <= 0 {
		return 0
	}
	if b.PressureCap > 0 && pressure > b.PressureCap {
		pressure = b.PressureCap
	}

	var sum float64
	var n int
	for i, cd := range cands {
		if len(cd.orders) != 1 {
			continue
		}
		for j := range plans[i] {
			if plans[i][j].Feasible() {
				sum += plans[i][j].Cost.Total
				n++
			}
		}
	}
	if n == 0 {
		// Nothing served alone is feasible, so there is no calibration anchor.
		// Zero rather than a fallback constant: with no evidence, do not bundle.
		return 0
	}
	return (sum / float64(n)) * pressure
}

// generate builds bundle candidates.
//
// Seed-and-extend, not subset enumeration. Every subset of pending orders up to
// MaxStops is O(n^MaxStops) per branch, which at 40 pending and 7 branches is
// tens of thousands of candidates each needing k! scored orderings. Instead each
// order seeds a bundle and is extended by its nearest compatible neighbours,
// giving MaxStops candidates per (seed, branch) pair. That can miss the globally
// best grouping; it is a documented approximation in the GROUPING step, while
// the SEQUENCING inside a chosen group stays exact.
//
// Singletons are always generated for EVERY order in the batch, uncapped by
// MaxSeeds, so bundling is never forced: if serving one order alone is
// cheaper, that row exists and can win. This has to hold for every order, not
// just the ones that got to seed a multi-stop bundle -- an order past the seed
// cap that also falls outside every seed's radius would otherwise get zero
// candidates and read as infeasible in explainUnplaced when it was really just
// never scored. MaxSeeds only bounds the expensive part: how many orders get
// to ANCHOR a multi-stop search and pull neighbours toward them.
func (b *Bundled) generate(eng *Engine, batch []*domain.Order, branches []BranchState, now time.Time) []bundle {
	maxStops := eng.Tours.MaxStops
	if maxStops < 1 {
		maxStops = 1
	}

	seeds := batch
	if b.MaxSeeds > 0 && len(seeds) > b.MaxSeeds {
		b.seedCapped += len(seeds) - b.MaxSeeds
		seeds = seeds[:b.MaxSeeds] // arrival order: oldest orders get first refusal
	}
	isSeed := make(map[string]bool, len(seeds))
	for _, o := range seeds {
		isSeed[o.ID] = true
	}

	seen := map[string]bool{}
	var out []bundle

	for _, bs := range branches {
		// Cheap structural filter first, so the geometry work below only ever
		// looks at orders this branch could actually fulfil.
		var servable []*domain.Order
		for _, o := range batch {
			if bs.Branch.Serves(o.Dest) && bs.Branch.ColdCapability.CanHold(o.ColdTier()) &&
				len(eng.Stock.Missing(bs.Branch.ID, o.SKUs())) == 0 {
				servable = append(servable, o)
			}
		}
		if len(servable) == 0 {
			continue
		}

		// Every servable order gets a solo row at this branch, seed cap or not.
		for _, o := range servable {
			addBundle(&out, seen, bs, []*domain.Order{o})
		}
		if maxStops == 1 {
			continue
		}

		for _, seed := range servable {
			if !isSeed[seed.ID] {
				continue // not a bundle anchor this round, but its singleton row above still stands
			}
			group := []*domain.Order{seed}

			// Neighbours of the seed, nearest first, deterministic on ties.
			type nb struct {
				o *domain.Order
				d float64
			}
			var nbs []nb
			for _, o := range servable {
				if o.ID == seed.ID {
					continue
				}
				// See RequireSameSlot's doc: only meaningful (and only
				// enabled) once PromiseBy is a rounded, shared slot end
				// rather than a continuous per-order deadline.
				if b.RequireSameSlot && !seed.PromiseBy.Equal(o.PromiseBy) {
					continue
				}
				dist := domain.HaversineM(seed.Dest, o.Dest)
				if dist <= b.RadiusM {
					nbs = append(nbs, nb{o, dist})
				}
			}
			sort.SliceStable(nbs, func(i, j int) bool {
				if nbs[i].d != nbs[j].d {
					return nbs[i].d < nbs[j].d
				}
				return nbs[i].o.ID < nbs[j].o.ID
			})

			units := seed.ItemCount()
			for _, n := range nbs {
				if len(group) >= maxStops {
					break
				}
				if eng.Tours.MaxUnits > 0 && units+n.o.ItemCount() > eng.Tours.MaxUnits {
					continue
				}
				group = append(group, n.o)
				units += n.o.ItemCount()
				// Every prefix is its own candidate, so a 3-stop bundle failing on a
				// hard constraint does not take the viable 2-stop one down with it.
				addBundle(&out, seen, bs, group)
			}
		}
	}
	return out
}

// addBundle appends a candidate unless an identical (branch, order set) already
// exists. Deduping matters: order A seeded with B and order B seeded with A
// produce the same tour, and scoring it twice would double its weight in the
// matrix while wasting the routing lookups.
func addBundle(out *[]bundle, seen map[string]bool, bs BranchState, group []*domain.Order) bool {
	ids := make([]string, len(group))
	for i, o := range group {
		ids[i] = o.ID
	}
	sort.Strings(ids)
	key := bs.Branch.ID + "|" + joinComma(ids)
	if seen[key] {
		return false
	}
	seen[key] = true
	cp := make([]*domain.Order, len(group))
	copy(cp, group)
	*out = append(*out, bundle{branch: bs, orders: cp, key: key})
	return true
}

// commit turns a winning plan into a Tour plus one Assignment per stop.
func (b *Bundled) commit(d Dispatcher, cd bundle, plan TourPlan, c *domain.Courier, now time.Time) error {
	byID := make(map[string]*domain.Order, len(cd.orders))
	for _, o := range cd.orders {
		byID[o.ID] = o
	}

	b.nextTourID++
	// Deterministic id from a per-policy counter: a random or clock-derived id
	// would make two runs of the same seed differ, breaking the A/B comparison.
	tourID := fmt.Sprintf("TR-%05d", b.nextTourID)
	tour := domain.NewTour(tourID, c.ID, cd.branch.Branch.ID, plan.Sequence, now)

	as := make([]domain.Assignment, 0, len(plan.Sequence))
	for i, id := range plan.Sequence {
		o, ok := byID[id]
		if !ok {
			return fmt.Errorf("bundled: plan names order %s which is not in the bundle", id)
		}
		as = append(as, domain.Assignment{
			OrderID:           o.ID,
			BranchID:          cd.branch.Branch.ID,
			CourierID:         c.ID,
			Policy:            b.Name(),
			TourID:            tourID,
			StopIndex:         i,
			CreatedAt:         now,
			CourierAtBranchAt: now.Add(plan.Cost.ToBranch),
			// Each stop carries its OWN projected ETA, not the tour's last. This is
			// what makes a per-order lateness check against ProjectedETA mean
			// anything on a tour.
			ProjectedETA: plan.ETAs[i],
		})
	}

	if err := d.CommitTour(tour, as, plan.Picking, now); err != nil {
		return err
	}

	b.tours++
	b.tourOrders += len(plan.Sequence)
	if len(plan.Sequence) > 1 {
		b.bundled += len(plan.Sequence)
	}
	for i, id := range plan.Sequence {
		o := byID[id]
		dec := b.explainCommitted(*o, cd, plan, c, i, now)
		d.RecordDecision(dec)
	}
	return nil
}

func derefOrders(in []*domain.Order) []domain.Order {
	out := make([]domain.Order, len(in))
	for i, o := range in {
		out[i] = *o
	}
	return out
}
