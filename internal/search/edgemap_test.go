package search

import "testing"

func TestEdgeMap2DSyntheticProbe(t *testing.T) {
	// Synthetic boundary: verdict is "BAD" iff a*2 + b >= 3.5, otherwise "OK".
	// Over a 5x5 grid on (load in [1, 2], caploss in [0, 4]) we should see a
	// clean monotone split where the upper-right corner is BAD and the
	// lower-left corner is OK.
	axes := [2]AxisSpec{
		{Lever: "load", Min: 1.0, Max: 2.0, Steps: 5},
		{Lever: "capacity_loss", Min: 0, Max: 4, Steps: 5},
	}
	probe := func(a, b float64) string {
		if a*2+b >= 3.5 {
			return "BAD"
		}
		return "OK"
	}
	grid := EdgeMap2D(axes, probe)
	if len(grid) != 5 {
		t.Fatalf("rows=%d want 5", len(grid))
	}
	for i, row := range grid {
		if len(row) != 5 {
			t.Fatalf("row %d: cols=%d want 5", i, len(row))
		}
	}
	if grid[0][0] != "OK" {
		t.Errorf("grid[0][0]=%q want OK", grid[0][0])
	}
	if grid[4][4] != "BAD" {
		t.Errorf("grid[4][4]=%q want BAD", grid[4][4])
	}
	// Monotone along axis 0 for each fixed j: once a row is BAD, every row
	// below it must also be BAD.
	for j := 0; j < 5; j++ {
		seenBad := false
		for i := 0; i < 5; i++ {
			if grid[i][j] == "BAD" {
				seenBad = true
			} else if seenBad {
				t.Errorf("non-monotone along axis0 at j=%d i=%d (%q)", j, i, grid[i][j])
			}
		}
	}
}

func TestAxisValuesEndpoints(t *testing.T) {
	ax := AxisSpec{Min: 1.0, Max: 2.0, Steps: 5}
	v := AxisValues(ax)
	if len(v) != 5 {
		t.Fatalf("len=%d want 5", len(v))
	}
	if v[0] != 1.0 {
		t.Errorf("v[0]=%f want 1.0", v[0])
	}
	if v[4] != 2.0 {
		t.Errorf("v[4]=%f want 2.0", v[4])
	}
}

func TestEdgeMap2DDegenerateAxis(t *testing.T) {
	// A 1-step axis should yield the midpoint value.
	axes := [2]AxisSpec{
		{Lever: "load", Min: 1.0, Max: 1.0, Steps: 1},
		{Lever: "dep_latency_ms", Min: 0, Max: 100, Steps: 3},
	}
	var seen []float64
	probe := func(a, b float64) string {
		seen = append(seen, b)
		return "OK"
	}
	grid := EdgeMap2D(axes, probe)
	if len(grid) != 1 || len(grid[0]) != 3 {
		t.Fatalf("got %dx%d want 1x3", len(grid), len(grid[0]))
	}
	if len(seen) != 3 || seen[0] != 0 || seen[2] != 100 {
		t.Errorf("seen=%v want [0,50,100]", seen)
	}
}
