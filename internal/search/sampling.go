// Package search holds the deterministic search primitives the engine's
// search arms (Section 12.1 M0 random, M1 sweep) and edge tracing (12.2) use:
// Latin-hypercube sampling, a soft-label logistic model for active
// refinement, and the 2D edge-map grid. The experiment semantics (which
// lever a coordinate drives, the confirmation rule) live in cmd/redline.
package search

import (
	"math"
	"math/rand"
)

// LHS returns n Latin-hypercube points in [0,1)^d: along every dimension each
// of the n equal strata holds exactly one point.
func LHS(rng *rand.Rand, n, d int) [][]float64 {
	pts := make([][]float64, n)
	for i := range pts {
		pts[i] = make([]float64, d)
	}
	for j := 0; j < d; j++ {
		perm := rng.Perm(n)
		for i := 0; i < n; i++ {
			pts[i][j] = (float64(perm[i]) + rng.Float64()) / float64(n)
		}
	}
	return pts
}

// FitLogistic fits p(bad | x) = sigmoid(w . x) to soft labels y in [0,1] by
// batch gradient descent with a small L2 penalty. x should include a constant
// 1 for the intercept. Returns nil for no data.
func FitLogistic(X [][]float64, y []float64) []float64 {
	if len(X) == 0 {
		return nil
	}
	w := make([]float64, len(X[0]))
	for it := 0; it < 2000; it++ {
		g := make([]float64, len(w))
		for i, x := range X {
			p := Sigmoid(Dot(w, x))
			for j := range w {
				g[j] += (p - y[i]) * x[j]
			}
		}
		for j := range w {
			w[j] -= 0.1 * (g[j]/float64(len(X)) + 0.01*w[j])
		}
	}
	return w
}

// Predict returns sigmoid(w . x); 0.5 when w is nil.
func Predict(w, x []float64) float64 {
	if w == nil {
		return 0.5
	}
	return Sigmoid(Dot(w, x))
}

// Sigmoid is the logistic function.
func Sigmoid(z float64) float64 { return 1 / (1 + math.Exp(-z)) }

// Dot is the inner product over the shorter of a and b.
func Dot(a, b []float64) float64 {
	s := 0.0
	for i := range a {
		if i < len(b) {
			s += a[i] * b[i]
		}
	}
	return s
}
