package metrics

import (
	"strings"
	"testing"
	"time"
)

func TestMultiSweepRenderIncludesEveryPolicy(t *testing.T) {
	ms := MultiSweep{
		Policies: []string{"greedy", "batched", "bundled"},
		Seed:     42,
		Promise:  45 * time.Minute,
		Orders:   100,
		Rows: []MultiSweepRow{
			{Couriers: 6, Reports: []Report{
				{OnTimeOfPlaced: 0.05, P90Delivery: 138 * time.Minute, KmPerOrder: 14.5, CourierUtilisation: 0.91},
				{OnTimeOfPlaced: 0.30, P90Delivery: 40 * time.Minute, KmPerOrder: 9.1},
				{OnTimeOfPlaced: 0.09, P90Delivery: 84 * time.Minute, KmPerOrder: 6.2},
			}},
		},
	}
	out := ms.Render()
	for _, want := range []string{"greedy", "batched", "bundled", "seed 42", "45m0s"} {
		if !strings.Contains(out, want) {
			t.Errorf("Render() missing %q:\n%s", want, out)
		}
	}
}

// The winner line is the fastest way to read a multi-policy sweep, so it has
// to pick correctly, including when the leader is not the first policy listed.
func TestMultiSweepRenderPicksTheActualBestPolicy(t *testing.T) {
	ms := MultiSweep{
		Policies: []string{"greedy", "batched", "bundled"},
		Rows: []MultiSweepRow{
			{Couriers: 6, Reports: []Report{
				{OnTimeOfPlaced: 0.10},
				{OnTimeOfPlaced: 0.30}, // batched wins here
				{OnTimeOfPlaced: 0.20},
			}},
			{Couriers: 12, Reports: []Report{
				{OnTimeOfPlaced: 0.40},
				{OnTimeOfPlaced: 0.35},
				{OnTimeOfPlaced: 0.60}, // bundled wins here
			}},
		},
	}
	out := ms.Render()
	if !strings.Contains(out, "6:batched") {
		t.Errorf("Render() did not credit batched as the winner at 6 couriers:\n%s", out)
	}
	if !strings.Contains(out, "12:bundled") {
		t.Errorf("Render() did not credit bundled as the winner at 12 couriers:\n%s", out)
	}
}

func TestMultiSweepRenderHandlesEmptyRows(t *testing.T) {
	ms := MultiSweep{Policies: []string{"greedy", "batched"}}
	out := ms.Render() // must not panic
	if !strings.Contains(out, "greedy vs batched") {
		t.Errorf("Render() with no rows still missing the header:\n%s", out)
	}
}
