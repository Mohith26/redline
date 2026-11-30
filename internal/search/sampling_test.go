package search

import (
	"math/rand"
	"testing"
)

func TestLHSStratified(t *testing.T) {
	pts := LHS(rand.New(rand.NewSource(7)), 8, 3)
	for j := 0; j < 3; j++ {
		seen := map[int]bool{}
		for _, p := range pts {
			if p[j] < 0 || p[j] >= 1 {
				t.Fatalf("out of range: %v", p[j])
			}
			seen[int(p[j]*8)] = true
		}
		if len(seen) != 8 {
			t.Fatalf("dim %d: %d strata hit, want 8", j, len(seen))
		}
	}
	a := LHS(rand.New(rand.NewSource(7)), 8, 3)
	if a[3][1] != pts[3][1] {
		t.Fatal("not deterministic for a fixed seed")
	}
}

func TestFitLogisticFindsDirection(t *testing.T) {
	// bad iff x1 > 0.6
	var X [][]float64
	var y []float64
	for i := 0; i < 20; i++ {
		x := float64(i) / 20
		X = append(X, []float64{1, x})
		if x > 0.6 {
			y = append(y, 1)
		} else {
			y = append(y, 0)
		}
	}
	w := FitLogistic(X, y)
	if !(Predict(w, []float64{1, 0.95}) > 0.5 && Predict(w, []float64{1, 0.05}) < 0.5) {
		t.Fatalf("model did not separate: w=%v", w)
	}
	if Predict(nil, nil) != 0.5 {
		t.Fatal("nil model must predict 0.5")
	}
}
