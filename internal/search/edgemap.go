// edgemap.go implements the 2D coarse edge map described in spec Section 12.2
// step 4. The caller picks two levers, supplies a probe that returns a verdict
// string for a given (a, b) point, and EdgeMap2D walks a Steps x Steps grid.
//
// This is deliberately dumb: no interpolation, no adaptive refinement. The
// grid output feeds the finding-page hero visualization (Section 4.3) and lets
// the verifier confirm the edge actually moved after a fix lands.
package search

// AxisSpec is one axis of the 2D edge map.
//
// Steps is the number of grid cells along this axis; the sampled values are
// Min + (Max-Min)*i/(Steps-1) for i in [0, Steps). Steps must be >= 2.
type AxisSpec struct {
	Lever string
	Min   float64
	Max   float64
	Steps int
}

// EdgeMap2D runs probe for every cell in a Steps_a x Steps_b grid and returns
// the verdict strings as grid[i][j], where i indexes axes[0] (outer) and j
// indexes axes[1] (inner). probe is called with the pair of raw axis values at
// the center of each cell.
//
// If either axis has Steps < 2, EdgeMap2D treats it as a single-cell axis at
// the midpoint of [Min, Max]. This keeps the caller code short on degenerate
// inputs; it does NOT silently clamp zero or negative counts for nefarious
// reasons - just so a caller can request a 1x5 strip map for one-lever
// hypotheses without a special case.
func EdgeMap2D(axes [2]AxisSpec, probe func(a, b float64) string) [][]string {
	rows := axes[0].Steps
	cols := axes[1].Steps
	if rows < 1 {
		rows = 1
	}
	if cols < 1 {
		cols = 1
	}
	grid := make([][]string, rows)
	for i := 0; i < rows; i++ {
		grid[i] = make([]string, cols)
		a := axisValue(axes[0], i, rows)
		for j := 0; j < cols; j++ {
			b := axisValue(axes[1], j, cols)
			grid[i][j] = probe(a, b)
		}
	}
	return grid
}

// axisValue returns the sampled value for cell `i` of `n` on axis `ax`.
//
// For n == 1 we return the midpoint of [Min, Max]. For n >= 2 we sample the
// endpoints inclusively: i=0 is Min, i=n-1 is Max.
func axisValue(ax AxisSpec, i, n int) float64 {
	if n <= 1 {
		return (ax.Min + ax.Max) / 2
	}
	return ax.Min + (ax.Max-ax.Min)*float64(i)/float64(n-1)
}

// AxisValues returns the sampled values along one axis. The caller uses it to
// label the grid rows/columns in edge_map.json.
func AxisValues(ax AxisSpec) []float64 {
	n := ax.Steps
	if n < 1 {
		n = 1
	}
	out := make([]float64, n)
	for i := 0; i < n; i++ {
		out[i] = axisValue(ax, i, n)
	}
	return out
}
