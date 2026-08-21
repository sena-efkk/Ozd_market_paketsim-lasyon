package optimizer

import (
	"fmt"
	"time"

	"marketpaket/internal/domain"
)

// DefaultBatchWindow is how long orders accumulate before a round is solved.
//
// The trade-off is direct: a longer window sees more orders together and matches
// them better, but every order in it pays the wait. Around a minute and a half
// is long enough to collect several orders during the evening peak while costing
// each of them less than the variance in picking time.
const DefaultBatchWindow = 90 * time.Second

// DefaultMaxBatch caps one round's matrix. Beyond this the round is solved in
// arrival order and the remainder rolls to the next window -- and the overflow is
// reported rather than silently dropped.
const DefaultMaxBatch = 200

// Batched accumulates orders for a window, then solves the whole round as one
// global assignment problem.
//
// This is the policy that beats Greedy, and the reason is structural rather than
// a better cost function -- both use the identical Engine. Greedy commits order
// by order, so it hands the only suitable courier for the order arriving in four
// seconds to the order in front of it. Batched sees both and can trade: give the
// second-best courier to the order that tolerates it, and the only workable
// courier to the order that does not.
//
// The cost of that is latency: every order waits up to one window before it is
// even considered.
type Batched struct {
	Window       time.Duration
	MaxBatch     int
	KeepRejected int

	lastRun time.Time
	rounds  int
	dropped int // orders deferred by the MaxBatch cap, reported by Stats
}

func NewBatched() *Batched {
	return &Batched{
		Window:       DefaultBatchWindow,
		MaxBatch:     DefaultMaxBatch,
		KeepRejected: DefaultKeepRejected,
	}
}

func (b *Batched) Name() string { return fmt.Sprintf("batched(%s)", b.Window) }

// Stats reports rounds solved and orders deferred by the batch cap, so a run can
// never claim full coverage while having quietly truncated a round.
func (b *Batched) Stats() (rounds, deferredByCap int) { return b.rounds, b.dropped }

func (b *Batched) Tick(eng *Engine, d Dispatcher, pending []*domain.Order, now time.Time) int {
	if b.lastRun.IsZero() {
		b.lastRun = now // start the first window from the first tick
		return 0
	}
	if now.Sub(b.lastRun) < b.Window {
		return 0 // still accumulating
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
		b.dropped += len(batch) - b.MaxBatch
		batch = batch[:b.MaxBatch] // arrival order, remainder rolls over
	}

	courierIdx := make(map[string]int, len(couriers))
	for j, c := range couriers {
		courierIdx[c.ID] = j
	}

	// Score every order against every courier, taking that pair's best branch.
	cands := make([][]domain.CostBreakdown, len(batch))
	best := make([][]*domain.CostBreakdown, len(batch))
	cost := make([][]float64, len(batch))

	for i, o := range batch {
		cands[i] = eng.Candidates(*o, branches, couriers, now)
		best[i] = make([]*domain.CostBreakdown, len(couriers))
		cost[i] = make([]float64, len(couriers))
		for j := range cost[i] {
			cost[i][j] = Infeasible
		}
		// Candidates is sorted cheapest-first, so the first feasible entry for a
		// courier is that pair's best branch.
		for k := range cands[i] {
			c := &cands[i][k]
			if !c.Feasible() {
				continue
			}
			j, ok := courierIdx[c.CourierID]
			if !ok || best[i][j] != nil {
				continue
			}
			best[i][j] = c
			cost[i][j] = c.Total
		}
	}

	rowCol := Assign(cost)

	assigned := 0
	for i, o := range batch {
		j := rowCol[i]
		if j < 0 || best[i][j] == nil {
			d.RecordDecision(b.explainUnassigned(*o, cands[i], best[i], couriers, rowCol, batch, i, now))
			continue
		}
		chosen := *best[i][j]

		// The matrix was built on the state at the top of the round; committing an
		// earlier order in this same round adds to a branch queue and can push a
		// later pair over a hard constraint. Re-check feasibility (not
		// optimality) before committing, and defer anything that no longer fits.
		bs, ok := branchByID(branches, chosen.BranchID)
		if ok {
			if fresh := eng.Score(*o, bs, couriers[j], now); !fresh.Feasible() {
				dec := Explain(*o, append([]domain.CostBreakdown{fresh}, cands[i]...), b.Name(), now, b.KeepRejected)
				dec.Summary = "Deferred: the round's own earlier assignments made this pair infeasible (" +
					fresh.Violations[0].Rule + "). Retried next window."
				d.RecordDecision(dec)
				continue
			}
		}

		dec := Explain(*o, reorderChosenFirst(cands[i], chosen), b.Name(), now, b.KeepRejected)
		dec.Summary = b.annotate(dec.Summary, cands[i], chosen)
		d.RecordDecision(dec)

		// chosen.Picking depends only on basket shape and the branch's fixed
		// BasePrepTime, neither of which shifts within a round, so it stays valid
		// even though chosen itself was scored against the round's opening queue
		// state. The queue wait itself is re-derived live inside Commit.
		if err := d.Commit(assignmentFrom(*o, chosen, b.Name(), now), chosen.Picking, now); err != nil {
			continue
		}
		assigned++
	}
	return assigned
}

// annotate adds the sentence only a batching policy can produce: whether the
// global solution deliberately passed over this order's own favourite courier.
func (b *Batched) annotate(summary string, all []domain.CostBreakdown, chosen domain.CostBreakdown) string {
	for _, c := range all {
		if !c.Feasible() {
			continue
		}
		if c.CourierID == chosen.CourierID && c.BranchID == chosen.BranchID {
			return summary // this order got its own first choice
		}
		return summary + fmt.Sprintf(" Batch note: %s via %s scored better for this order alone (%.0f vs %.0f), but was needed elsewhere in the round.",
			c.CourierID, c.BranchName, c.Total, chosen.Total)
	}
	return summary
}

// explainUnassigned says why an order left a round empty-handed. The useful case
// is the one greedy can never report: the order had a feasible courier, and the
// round gave it to someone who needed it more.
func (b *Batched) explainUnassigned(o domain.Order, all []domain.CostBreakdown, best []*domain.CostBreakdown,
	couriers []*domain.Courier, rowCol []int, batch []*domain.Order, self int, now time.Time) domain.Decision {

	dec := Explain(o, all, b.Name(), now, b.KeepRejected)
	dec.Chosen = nil // nothing was committed this round

	// Find this order's best courier and who took it instead.
	bestJ, bestScore := -1, 0.0
	for j, cb := range best {
		if cb == nil {
			continue
		}
		if bestJ < 0 || cb.Total < bestScore {
			bestJ, bestScore = j, cb.Total
		}
	}
	if bestJ < 0 {
		return dec // genuinely infeasible everywhere; Explain already said so
	}
	winner := ""
	for i, j := range rowCol {
		if j == bestJ && i != self {
			winner = batch[i].ID
			break
		}
	}
	if winner == "" {
		dec.Summary = fmt.Sprintf("Held: %s was feasible via %s but the round had no spare courier for this order. Retried next window.",
			couriers[bestJ].ID, best[bestJ].BranchName)
		return dec
	}
	dec.Summary = fmt.Sprintf("Held: this order's best option was %s via %s (score %.0f), but the round assigned that courier to %s, where it saved more. Retried next window.",
		couriers[bestJ].ID, best[bestJ].BranchName, bestScore, winner)
	return dec
}

// reorderChosenFirst puts the committed candidate at index 0 so Explain treats
// it as the winner. The global solution need not be this order's local optimum,
// which is exactly the point of batching.
func reorderChosenFirst(cands []domain.CostBreakdown, chosen domain.CostBreakdown) []domain.CostBreakdown {
	out := make([]domain.CostBreakdown, 0, len(cands))
	out = append(out, chosen)
	for _, c := range cands {
		if c.BranchID == chosen.BranchID && c.CourierID == chosen.CourierID {
			continue
		}
		out = append(out, c)
	}
	return out
}

func branchByID(branches []BranchState, id string) (BranchState, bool) {
	for _, b := range branches {
		if b.Branch.ID == id {
			return b, true
		}
	}
	return BranchState{}, false
}
