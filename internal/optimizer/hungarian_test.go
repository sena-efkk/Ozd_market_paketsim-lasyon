package optimizer

import (
	"math"
	"math/rand"
	"testing"
)

// bruteForce is the reference implementation: it enumerates every injective
// partial assignment and returns the best (cardinality, cost) pair under the
// objective the solver targets -- maximise matched pairs first, then minimise
// cost. Only usable for tiny matrices, which is what makes it trustworthy.
//
// Crucially it allows a row to go unmatched voluntarily. An earlier version
// forced the first rows onto the available columns, which made it report worse
// results than the solver whenever rows outnumbered columns.
func bruteForce(cost [][]float64) (card int, total float64) {
	n := len(cost)
	if n == 0 {
		return 0, 0
	}
	m := len(cost[0])
	usedCol := make([]bool, m)
	bestCard, bestCost := 0, 0.0

	var walk func(row, card int, acc float64)
	walk = func(row, card int, acc float64) {
		if row == n {
			if card > bestCard || (card == bestCard && acc < bestCost) {
				bestCard, bestCost = card, acc
			}
			return
		}
		walk(row+1, card, acc) // leave this row unmatched
		for j := 0; j < m; j++ {
			if usedCol[j] || cost[row][j] >= Infeasible {
				continue
			}
			usedCol[j] = true
			walk(row+1, card+1, acc+cost[row][j])
			usedCol[j] = false
		}
	}
	walk(0, 0, 0)
	return bestCard, bestCost
}

// cardinality counts matched rows in a solver result.
func cardinality(rowCol []int) int {
	n := 0
	for _, j := range rowCol {
		if j >= 0 {
			n++
		}
	}
	return n
}

func TestAssignMatchesBruteForceOnSquareMatrices(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	for size := 1; size <= 6; size++ {
		for trial := 0; trial < 200; trial++ {
			cost := randomCost(rnd, size, size, 0)
			rowCol := Assign(cost)
			gotCard, gotCost := cardinality(rowCol), TotalCost(cost, rowCol)
			wantCard, wantCost := bruteForce(cost)
			if gotCard != wantCard {
				t.Fatalf("size %d trial %d: matched %d pairs, optimum matches %d", size, trial, gotCard, wantCard)
			}
			if math.Abs(gotCost-wantCost) > 1e-6 {
				t.Fatalf("size %d trial %d: cost %.4f, optimum %.4f\n%v", size, trial, gotCost, wantCost, cost)
			}
		}
	}
}

func TestAssignMatchesBruteForceOnRectangularMatrices(t *testing.T) {
	rnd := rand.New(rand.NewSource(2))
	shapes := [][2]int{{1, 4}, {2, 5}, {3, 6}, {4, 2}, {5, 3}, {6, 1}, {3, 3}}
	for _, s := range shapes {
		rows, cols := s[0], s[1]
		for trial := 0; trial < 200; trial++ {
			cost := randomCost(rnd, rows, cols, 0)
			rowCol := Assign(cost)
			gotCard, gotCost := cardinality(rowCol), TotalCost(cost, rowCol)
			wantCard, wantCost := bruteForce(cost)
			if gotCard != wantCard {
				t.Fatalf("%dx%d trial %d: matched %d, optimum matches %d", rows, cols, trial, gotCard, wantCard)
			}
			if math.Abs(gotCost-wantCost) > 1e-6 {
				t.Fatalf("%dx%d trial %d: cost %.4f, optimum %.4f", rows, cols, trial, gotCost, wantCost)
			}
			assertValidAssignment(t, rowCol, rows, cols)
			// Every row must be matched when columns are plentiful.
			if cols >= rows {
				for i, j := range rowCol {
					if j < 0 {
						t.Fatalf("%dx%d: row %d unmatched despite spare columns", rows, cols, i)
					}
				}
			}
		}
	}
}

// TestAssignRespectsInfeasiblePairs is the property the dispatcher depends on:
// a hard-constraint violation must never be matched, even when that leaves a
// courier idle.
func TestAssignRespectsInfeasiblePairs(t *testing.T) {
	rnd := rand.New(rand.NewSource(3))
	for trial := 0; trial < 500; trial++ {
		rows, cols := 1+rnd.Intn(5), 1+rnd.Intn(5)
		cost := randomCost(rnd, rows, cols, 0.4) // 40% of pairs infeasible
		rowCol := Assign(cost)
		for i, j := range rowCol {
			if j >= 0 && cost[i][j] >= Infeasible {
				t.Fatalf("trial %d: matched infeasible pair (%d,%d)", trial, i, j)
			}
		}
		assertValidAssignment(t, rowCol, rows, cols)
		gotCard, gotCost := cardinality(rowCol), TotalCost(cost, rowCol)
		wantCard, wantCost := bruteForce(cost)
		if gotCard != wantCard {
			t.Fatalf("trial %d (%dx%d): matched %d pairs, optimum matches %d", trial, rows, cols, gotCard, wantCard)
		}
		if math.Abs(gotCost-wantCost) > 1e-6 {
			t.Fatalf("trial %d (%dx%d): cost %.4f, optimum %.4f", trial, rows, cols, gotCost, wantCost)
		}
	}
}

func TestAssignAllPairsInfeasible(t *testing.T) {
	cost := [][]float64{
		{Infeasible, Infeasible},
		{Infeasible, Infeasible},
	}
	for i, j := range Assign(cost) {
		if j >= 0 {
			t.Errorf("row %d matched to %d despite every pair being infeasible", i, j)
		}
	}
}

// TestAssignBeatsGreedyOnTheClassicTrap is the concrete reason batching exists.
// Row 0 arrives first and greedily takes column 0, which is marginally better
// for it but is the only workable column for row 1.
func TestAssignBeatsGreedyOnTheClassicTrap(t *testing.T) {
	cost := [][]float64{
		{10, 11},  // row 0 slightly prefers col 0
		{12, 900}, // row 1 is nearly stuck with col 0
	}
	greedy := cost[0][0] + cost[1][1] // 10 + 900
	_, optimal := bruteForce(cost)
	solved := TotalCost(cost, Assign(cost))
	if solved != optimal {
		t.Fatalf("solver returned %.0f, brute force optimum is %.0f", solved, optimal)
	}
	t.Logf("greedy total=%.0f  global optimum=%.0f", greedy, optimal)
	if optimal >= greedy {
		t.Fatalf("global assignment %.0f should beat the greedy %.0f", optimal, greedy)
	}
	if optimal != 23 { // 11 + 12
		t.Errorf("want optimum 23, got %.0f", optimal)
	}
}

func TestAssignIsDeterministic(t *testing.T) {
	rnd := rand.New(rand.NewSource(9))
	cost := randomCost(rnd, 6, 6, 0.2)
	first := Assign(cost)
	for run := 0; run < 30; run++ {
		got := Assign(cost)
		for i := range first {
			if got[i] != first[i] {
				t.Fatalf("run %d differs at row %d: %d vs %d", run, i, got[i], first[i])
			}
		}
	}
}

// TestAssignTiedCostsStayStable pins that an all-equal matrix produces the same
// matching every time; otherwise two runs of the same seed diverge.
func TestAssignTiedCostsStayStable(t *testing.T) {
	cost := make([][]float64, 5)
	for i := range cost {
		cost[i] = []float64{100, 100, 100, 100, 100}
	}
	first := Assign(cost)
	for run := 0; run < 20; run++ {
		got := Assign(cost)
		for i := range first {
			if got[i] != first[i] {
				t.Fatalf("tied matrix is not stable: run %d row %d gave %d, want %d", run, i, got[i], first[i])
			}
		}
	}
	t.Logf("stable tie-break assignment: %v", first)
}

func TestAssignEmptyInputs(t *testing.T) {
	if got := Assign(nil); got != nil {
		t.Errorf("nil matrix should give nil, got %v", got)
	}
	got := Assign([][]float64{{}, {}})
	if len(got) != 2 || got[0] != -1 || got[1] != -1 {
		t.Errorf("zero columns should leave every row unmatched, got %v", got)
	}
}

func randomCost(rnd *rand.Rand, rows, cols int, infeasibleRate float64) [][]float64 {
	c := make([][]float64, rows)
	for i := range c {
		c[i] = make([]float64, cols)
		for j := range c[i] {
			if infeasibleRate > 0 && rnd.Float64() < infeasibleRate {
				c[i][j] = Infeasible
				continue
			}
			c[i][j] = math.Round(rnd.Float64()*10000) / 10
		}
	}
	return c
}

func assertValidAssignment(t *testing.T, rowCol []int, rows, cols int) {
	t.Helper()
	if len(rowCol) != rows {
		t.Fatalf("want %d rows in result, got %d", rows, len(rowCol))
	}
	seen := make(map[int]int, cols)
	for i, j := range rowCol {
		if j < -1 || j >= cols {
			t.Fatalf("row %d assigned out-of-range column %d", i, j)
		}
		if j == -1 {
			continue
		}
		if prev, dup := seen[j]; dup {
			t.Fatalf("column %d assigned to both row %d and row %d", j, prev, i)
		}
		seen[j] = i
	}
}
