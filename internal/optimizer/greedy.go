package optimizer

import (
	"time"

	"marketpaket/internal/domain"
)

// DefaultKeepRejected is how many losing candidates each decision retains for
// the explanation panel. Counts stay exact regardless of this cap.
const DefaultKeepRejected = 5

// Greedy assigns each pending order to its cheapest feasible candidate the
// moment it is seen, oldest order first.
//
// This is the baseline, and it is kept permanently rather than replaced. Every
// later policy has to beat it on the same seed, and a policy with no baseline to
// beat is an assertion rather than a result. It is also close to what a rule of
// thumb like "nearest store, nearest courier" does in practice, which makes it
// the fair thing to compare against.
//
// Its known weakness: deciding one order at a time cannot see that the courier
// it just consumed was the only good option for the order arriving four seconds
// later.
type Greedy struct {
	KeepRejected int
}

func NewGreedy() *Greedy { return &Greedy{KeepRejected: DefaultKeepRejected} }

func (g *Greedy) Name() string { return "greedy" }

func (g *Greedy) Tick(eng *Engine, d Dispatcher, pending []*domain.Order, now time.Time) int {
	branches := d.Branches()
	assigned := 0

	for i, o := range pending {
		// Refetched every iteration: the previous commit consumed a courier and
		// added to a branch queue, and the next order must be scored against
		// that reality rather than against the state at the top of the tick.
		couriers := d.AvailableCouriers(now)
		if len(couriers) == 0 {
			for _, rest := range pending[i:] {
				d.RecordDecision(noCourierDecision(*rest, g.Name(), now))
			}
			break
		}

		cands := eng.Candidates(*o, branches, couriers, now)
		dec := Explain(*o, cands, g.Name(), now, g.KeepRejected)
		d.RecordDecision(dec)
		if dec.Chosen == nil {
			continue // no feasible branch/courier; retried next tick
		}

		if err := d.Commit(assignmentFrom(*o, *dec.Chosen, g.Name(), now), dec.Chosen.Picking, now); err != nil {
			continue
		}
		assigned++
	}
	return assigned
}
