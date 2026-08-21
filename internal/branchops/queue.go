package branchops

import (
	"sort"
	"time"
)

// Queue tracks concurrent picking at one branch.
//
// A branch has a fixed number of pickers. While one is free a basket starts
// immediately; once all are busy a new basket waits for a picker to free up.
// That wait is what makes a busy nearby branch worse than an idle distant one,
// and it is the answer to "why not the closest store".
type Queue struct {
	pickers int
	// committed holds one completion time per basket already accepted -- both
	// actively being picked and waiting -- kept ascending. It may exceed
	// pickers, which is exactly the backlog case.
	committed []time.Time
}

func NewQueue(pickers int) *Queue {
	if pickers <= 0 {
		panic("branchops: pickers must be positive")
	}
	return &Queue{pickers: pickers}
}

func (q *Queue) Pickers() int { return q.pickers }

// release drops baskets finished at or before now.
func (q *Queue) release(now time.Time) {
	i := 0
	for i < len(q.committed) && !q.committed[i].After(now) {
		i++
	}
	if i > 0 {
		q.committed = q.committed[i:]
	}
}

// Wait reports how long a basket arriving at now waits before picking starts.
// Read-only: the optimizer calls it while scoring candidates it may not choose.
//
// With n baskets already committed and c pickers, an arrival is the (n+1)-th in
// line and can start once the (n+1-c)-th of them completes -- index n-c when
// sorted ascending. Looking at committed[0] instead would hand the arrival a slot
// an already-queued basket has claimed, understating the wait.
func (q *Queue) Wait(now time.Time) time.Duration {
	q.release(now)
	n := len(q.committed)
	if n < q.pickers {
		return 0
	}
	if d := q.committed[n-q.pickers].Sub(now); d > 0 {
		return d
	}
	return 0
}

// Committed reports baskets accepted and not yet finished, picking plus waiting.
func (q *Queue) Committed(now time.Time) int {
	q.release(now)
	return len(q.committed)
}

// Busy reports how many pickers are actively occupied at now, capped at Pickers.
func (q *Queue) Busy(now time.Time) int {
	if n := q.Committed(now); n < q.pickers {
		return n
	}
	return q.pickers
}

// Depth reports baskets waiting beyond the available pickers.
func (q *Queue) Depth(now time.Time) int {
	if d := q.Committed(now) - q.pickers; d > 0 {
		return d
	}
	return 0
}

// Reserve commits a basket of duration dur arriving at now, and returns the time
// picking will complete. Only the chosen candidate reserves.
func (q *Queue) Reserve(now time.Time, dur time.Duration) time.Time {
	done := now.Add(q.Wait(now)).Add(dur)
	q.committed = append(q.committed, done)
	sort.Slice(q.committed, func(i, j int) bool { return q.committed[i].Before(q.committed[j]) })
	return done
}

// Utilisation is the fraction of pickers occupied at now, in [0,1].
func (q *Queue) Utilisation(now time.Time) float64 {
	return float64(q.Busy(now)) / float64(q.pickers)
}
