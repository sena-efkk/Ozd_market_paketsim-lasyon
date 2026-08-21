package optimizer

import "math"

// Infeasible is the sentinel cost for a pair that must not be matched.
//
// A true +Inf breaks the potentials the algorithm maintains, so an infeasible
// pair gets a very large finite cost instead and is filtered out of the result.
// It has to stay well above any real score yet far below math.MaxFloat64, or
// adding it to a potential overflows.
const Infeasible = 1e12

// Assign solves the rectangular linear assignment problem: given cost[i][j] for
// row i and column j, choose at most one column per row and at most one row per
// column so that total cost is minimised.
//
// It returns rowCol, where rowCol[i] is the column matched to row i, or -1 when
// row i is left unmatched (which happens whenever there are more rows than
// columns, or every remaining pair is Infeasible).
//
// This is the Jonker-Volgenant shortest-augmenting-path form of Kuhn-Munkres,
// O(n^2*m). It is written out rather than pulled from a solver library because
// the whole point of the exercise is a dispatcher whose choices can be
// explained, and because a hand-rolled O(n^3) matcher over a handful of orders
// and couriers is not the bottleneck.
//
// Global matching is what a per-order greedy loop cannot do: greedy hands the
// only good courier for order B to order A because A arrived four seconds
// earlier. Here both orders are considered together.
func Assign(cost [][]float64) []int {
	n := len(cost)
	if n == 0 {
		return nil
	}
	m := len(cost[0])
	if m == 0 {
		out := make([]int, n)
		for i := range out {
			out[i] = -1
		}
		return out
	}

	// The algorithm requires rows <= cols. Transpose when it does not hold, and
	// map the answer back at the end.
	if n > m {
		t := make([][]float64, m)
		for j := 0; j < m; j++ {
			t[j] = make([]float64, n)
			for i := 0; i < n; i++ {
				t[j][i] = cost[i][j]
			}
		}
		colRow := solveTall(t, m, n)
		rowCol := make([]int, n)
		for i := range rowCol {
			rowCol[i] = -1
		}
		for j, i := range colRow {
			if i >= 0 {
				rowCol[i] = j
			}
		}
		return rowCol
	}
	return solveTall(cost, n, m)
}

// solveTall assumes n <= m and returns rowCol of length n.
func solveTall(cost [][]float64, n, m int) []int {
	const inf = math.MaxFloat64 / 4

	// 1-indexed working arrays, index 0 is the virtual start node.
	u := make([]float64, n+1) // row potentials
	v := make([]float64, m+1) // column potentials
	match := make([]int, m+1) // match[j] = row assigned to column j, 0 = free
	way := make([]int, m+1)   // predecessor column on the augmenting path
	minv := make([]float64, m+1)
	used := make([]bool, m+1)

	for i := 1; i <= n; i++ {
		match[0] = i
		j0 := 0
		for j := 0; j <= m; j++ {
			minv[j] = inf
			used[j] = false
			way[j] = 0
		}

		// Grow a shortest augmenting path from row i until it reaches a free column.
		for {
			used[j0] = true
			i0 := match[j0]
			delta := inf
			j1 := -1
			for j := 1; j <= m; j++ {
				if used[j] {
					continue
				}
				cur := cost[i0-1][j-1] - u[i0] - v[j]
				if cur < minv[j] {
					minv[j] = cur
					way[j] = j0
				}
				if minv[j] < delta {
					delta = minv[j]
					j1 = j
				}
			}
			if j1 < 0 {
				break // no reachable column; row i stays unmatched
			}
			for j := 0; j <= m; j++ {
				if used[j] {
					u[match[j]] += delta
					v[j] -= delta
				} else {
					minv[j] -= delta
				}
			}
			j0 = j1
			if match[j0] == 0 {
				break
			}
		}
		if j0 == 0 {
			continue
		}
		// Walk the path back, flipping matches along it.
		for j0 != 0 {
			j1 := way[j0]
			match[j0] = match[j1]
			j0 = j1
		}
	}

	rowCol := make([]int, n)
	for i := range rowCol {
		rowCol[i] = -1
	}
	for j := 1; j <= m; j++ {
		if r := match[j]; r > 0 {
			// Drop pairs the caller marked unmatchable: the solver will use one
			// to fill a slot when nothing else is left.
			if cost[r-1][j-1] >= Infeasible {
				continue
			}
			rowCol[r-1] = j - 1
		}
	}
	return rowCol
}

// TotalCost sums the cost of an assignment, skipping unmatched rows.
func TotalCost(cost [][]float64, rowCol []int) float64 {
	var t float64
	for i, j := range rowCol {
		if j >= 0 {
			t += cost[i][j]
		}
	}
	return t
}
