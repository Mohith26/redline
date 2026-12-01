package replay

// fromrun.go builds replay bundles from the artifacts `redline run` leaves
// on disk. Everything in a bundle produced here is measured: per-second
// rows from rl-load's --agg-json output, the service list from
// servicemap.json, and edges from the target's own compose depends_on.
// Nothing is interpolated or synthesised. Where Redline does not record a
// quantity (for example per-tier metrics), the bundle leaves it unset and
// the web app renders it as unknown.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// AggTick is one per-second row of rl-load's --agg-json output.
type AggTick struct {
	OfferedRPS     float64        `json:"offered_rps"`
	CompletedRPS   float64        `json:"completed_rps"`
	Goodput        float64        `json:"goodput_2xx_within_slo"`
	ErrorsByClass  map[string]int `json:"errors_by_class,omitempty"`
	P50MS          float64        `json:"p50_ms"`
	P95MS          float64        `json:"p95_ms"`
	P99MS          float64        `json:"p99_ms"`
	RetriesInFly   float64        `json:"retries_in_flight"`
	ScheduleLagPct float64        `json:"schedule_lag_pct"`
}

// ReadAgg parses an agg jsonl file. A trailing row with zero offered load
// (rl-load writes one while draining in-flight requests at shutdown) is
// dropped: it is not part of the scheduled experiment.
func ReadAgg(path string) ([]AggTick, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []AggTick
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var t AggTick
		if err := json.Unmarshal([]byte(line), &t); err != nil {
			// A partially written last line during a live run is expected.
			break
		}
		out = append(out, t)
	}
	if n := len(out); n > 0 && out[n-1].OfferedRPS == 0 {
		out = out[:n-1]
	}
	return out, sc.Err()
}

// Windows are the judge protocol windows of one experiment, in seconds from
// the first agg row. They mirror cmd/redline's runExperimentSeeded, which
// uses warmup/baseline/trigger/recovery of 5/15/20/20 s (standard) scaled by
// 0.4 for the fast profile. We infer the scale from the observed row count
// rather than trusting a profile string, because older runs recorded "fast"
// while still using 60 s experiments.
type Windows struct {
	WarmupEnd   float64 `json:"warmup_end"`
	BaselineEnd float64 `json:"baseline_end"`
	TriggerEnd  float64 `json:"trigger_end"`
	RecoveryEnd float64 `json:"recovery_end"`
}

// InferWindows returns the protocol windows for an experiment with n rows.
func InferWindows(n int) Windows {
	scale := 1.0
	if n > 0 && n < 45 {
		scale = 0.4
	}
	return Windows{
		WarmupEnd:   math.Round(5 * scale),
		BaselineEnd: math.Round(20 * scale),
		TriggerEnd:  math.Round(40 * scale),
		RecoveryEnd: math.Round(60 * scale),
	}
}

// RunStats are summary numbers for one experiment, all computed from rows.
type RunStats struct {
	Rows           int     `json:"rows"`
	OfferedMean    float64 `json:"offered_rps_mean"`
	GoodputMin     float64 `json:"goodput_min"`
	GoodputMedian  float64 `json:"goodput_median"`
	GoodputTail    float64 `json:"goodput_tail"` // median over the last 10 rows
	P99Median      float64 `json:"p99_ms_median"`
	FirstCollapseT float64 `json:"first_collapse_t"` // first t with goodput < 0.5, -1 if none
}

// Stats summarises rows.
func Stats(rows []AggTick) RunStats {
	s := RunStats{Rows: len(rows), FirstCollapseT: -1}
	if len(rows) == 0 {
		return s
	}
	g := make([]float64, len(rows))
	p := make([]float64, len(rows))
	var off float64
	s.GoodputMin = math.Inf(1)
	for i, r := range rows {
		g[i] = r.Goodput
		p[i] = r.P99MS
		off += r.OfferedRPS
		if r.Goodput < s.GoodputMin {
			s.GoodputMin = r.Goodput
		}
		if s.FirstCollapseT < 0 && r.Goodput < 0.5 {
			s.FirstCollapseT = float64(i)
		}
	}
	s.OfferedMean = off / float64(len(rows))
	s.GoodputMedian = median(g)
	s.P99Median = median(p)
	tail := g
	if len(tail) > 10 {
		tail = tail[len(tail)-10:]
	}
	s.GoodputTail = median(tail)
	return s
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	c := append([]float64(nil), xs...)
	sort.Float64s(c)
	m := len(c) / 2
	if len(c)%2 == 1 {
		return c[m]
	}
	return (c[m-1] + c[m]) / 2
}

// ServiceMapLite is the subset of servicemap.json the topology needs.
type ServiceMapLite struct {
	Services []struct {
		Name     string `json:"name"`
		Replicas int    `json:"replicas"`
		Entry    bool   `json:"entry"`
	} `json:"services"`
	Edges []struct {
		From  string `json:"from"`
		To    string `json:"to"`
		Proto string `json:"proto"`
	} `json:"edges"`
}

type composeFile struct {
	Services map[string]struct {
		Ports     yaml.Node `yaml:"ports"`
		DependsOn yaml.Node `yaml:"depends_on"`
		Deploy    struct {
			Replicas int `yaml:"replicas"`
		} `yaml:"deploy"`
	} `yaml:"services"`
}

// TopologyFromRunDir builds the static topology for an investigation from
// servicemap.json, falling back to (and enriching with) the target's
// compose.yaml under worktree/. The generator node is Redline's own load
// generator; edges into the fleet start at the compose service that
// publishes a port (the entry). Layout is a left-to-right layering by
// distance from the generator.
func TopologyFromRunDir(dir string) (Topology, error) {
	type svc struct {
		name     string
		replicas int
		entry    bool
	}
	var services []svc
	idx := map[string]int{}
	add := func(name string) int {
		if i, ok := idx[name]; ok {
			return i
		}
		idx[name] = len(services)
		services = append(services, svc{name: name, replicas: 1})
		return idx[name]
	}
	var edges []Edge
	seenEdge := map[string]bool{}
	addEdge := func(from, to, proto string) {
		k := from + "->" + to
		if from == to || seenEdge[k] {
			return
		}
		seenEdge[k] = true
		edges = append(edges, Edge{From: from, To: to, Proto: proto})
	}

	if raw, err := os.ReadFile(filepath.Join(dir, "servicemap.json")); err == nil {
		var sm ServiceMapLite
		if err := json.Unmarshal(raw, &sm); err == nil {
			for _, s := range sm.Services {
				i := add(s.Name)
				if s.Replicas > 0 {
					services[i].replicas = s.Replicas
				}
				services[i].entry = services[i].entry || s.Entry
			}
			for _, e := range sm.Edges {
				add(e.From)
				add(e.To)
				addEdge(e.From, e.To, e.Proto)
			}
		}
	}
	var cf composeFile
	for _, name := range []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"} {
		raw, err := os.ReadFile(filepath.Join(dir, "worktree", name))
		if err != nil {
			continue
		}
		if err := yaml.Unmarshal(raw, &cf); err == nil {
			break
		}
	}
	names := make([]string, 0, len(cf.Services))
	for n := range cf.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		c := cf.Services[n]
		i := add(n)
		if c.Deploy.Replicas > services[i].replicas {
			services[i].replicas = c.Deploy.Replicas
		}
		if c.Ports.Kind == yaml.SequenceNode && len(c.Ports.Content) > 0 {
			services[i].entry = true
		}
		for _, dep := range dependsOn(c.DependsOn) {
			add(dep)
			addEdge(n, dep, "http")
		}
	}
	// Redline's compose override (written next to the run) carries the
	// fleet size the engine actually ran, for example deploy.replicas: 6.
	if raw, err := os.ReadFile(filepath.Join(dir, "compose.override.yaml")); err == nil {
		var ov composeFile
		if yaml.Unmarshal(raw, &ov) == nil {
			for n, c := range ov.Services {
				if i, ok := idx[n]; ok && c.Deploy.Replicas > services[i].replicas {
					services[i].replicas = c.Deploy.Replicas
				}
			}
		}
	}
	if len(services) == 0 {
		return Topology{}, fmt.Errorf("replay: no services found in %s", dir)
	}
	// If nothing claims to be the entry, pick services nobody depends on.
	hasEntry := false
	for _, s := range services {
		hasEntry = hasEntry || s.entry
	}
	if !hasEntry {
		incoming := map[string]bool{}
		for _, e := range edges {
			incoming[e.To] = true
		}
		for i := range services {
			if !incoming[services[i].name] {
				services[i].entry = true
			}
		}
	}

	// Expand replicas into nodes. A service with n>1 replicas becomes n
	// nodes "svc-1".."svc-n" so pausing one can grey it out on its own.
	nodeIDs := map[string][]string{}
	var nodes []Node
	nodes = append(nodes, Node{ID: "gen", Service: "rl-load", Role: "generator"})
	for _, s := range services {
		role := "dependency"
		if s.entry {
			role = "entry"
		}
		if s.replicas <= 1 {
			nodes = append(nodes, Node{ID: s.name, Service: s.name, Role: role})
			nodeIDs[s.name] = []string{s.name}
			continue
		}
		if s.entry {
			role = "replica"
		}
		for r := 1; r <= s.replicas; r++ {
			id := s.name + "-" + strconv.Itoa(r)
			nodes = append(nodes, Node{ID: id, Service: s.name, Role: role})
			nodeIDs[s.name] = append(nodeIDs[s.name], id)
		}
	}
	var outEdges []Edge
	for _, s := range services {
		if s.entry {
			for _, id := range nodeIDs[s.name] {
				outEdges = append(outEdges, Edge{From: "gen", To: id, Proto: "http"})
			}
		}
	}
	for _, e := range edges {
		for _, a := range nodeIDs[e.From] {
			for _, b := range nodeIDs[e.To] {
				outEdges = append(outEdges, Edge{From: a, To: b, Proto: e.Proto})
			}
		}
	}
	top := Topology{Nodes: nodes, Edges: outEdges}
	layout(&top)
	return top, nil
}

func dependsOn(n yaml.Node) []string {
	var out []string
	switch n.Kind {
	case yaml.SequenceNode:
		for _, c := range n.Content {
			if c.Kind == yaml.ScalarNode {
				out = append(out, c.Value)
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			out = append(out, n.Content[i].Value)
		}
	}
	return out
}

// layout assigns x by BFS depth from the generator and spreads y within a
// layer. Coordinates are normalised to [0,1].
func layout(t *Topology) {
	depth := map[string]int{"gen": 0}
	adj := map[string][]string{}
	for _, e := range t.Edges {
		adj[e.From] = append(adj[e.From], e.To)
	}
	q := []string{"gen"}
	for len(q) > 0 {
		cur := q[0]
		q = q[1:]
		for _, nx := range adj[cur] {
			if _, ok := depth[nx]; !ok {
				depth[nx] = depth[cur] + 1
				q = append(q, nx)
			}
		}
	}
	maxD := 0
	for _, n := range t.Nodes {
		d, ok := depth[n.ID]
		if !ok {
			d = 1
			depth[n.ID] = d
		}
		if d > maxD {
			maxD = d
		}
	}
	layers := map[int][]int{}
	for i, n := range t.Nodes {
		layers[depth[n.ID]] = append(layers[depth[n.ID]], i)
	}
	for d, idxs := range layers {
		x := 0.5
		if maxD > 0 {
			x = 0.08 + 0.84*float64(d)/float64(maxD)
		}
		for k, i := range idxs {
			t.Nodes[i].X = x
			t.Nodes[i].Y = (float64(k) + 1) / (float64(len(idxs)) + 1)
		}
	}
}

// BuildOptions tune BuildFromAgg.
type BuildOptions struct {
	RunID string
	// SLOMS marks the entry node "saturated" when p99 exceeds it. Zero
	// disables that rule (only the goodput rule applies).
	SLOMS float64
	// BaselineRPS, when >0, lets the bundle label the offered load as a
	// multiple of the investigation's baseline run.
	BaselineRPS float64
}

// BuildFromAgg turns measured per-second rows into a bundle.
//
// What each field means (and does not mean):
//   - goodput[t] is rl-load's goodput_2xx_within_slo for second t.
//   - edge gen->entry carries offered_rps as flow, p50 as latency, and
//     100*(1-goodput) as err_pct.
//   - edges inside the fleet carry completed_rps as flow, the end-to-end
//     completion rate. Redline does not yet record per-tier metrics, so
//     inner edges show the same end-to-end rate on every hop.
//   - the entry node is "saturated" when goodput < 0.5 or p99 > SLO.
//   - events: the judge's protocol windows (baseline, trigger, recovery) as
//     bands, plus a "load_note" event that states whether the offered load
//     actually changed between windows, computed from the rows.
func BuildFromAgg(top Topology, rows []AggTick, o BuildOptions) *Bundle {
	entryIDs := map[string]bool{}
	for _, e := range top.Edges {
		if e.From == "gen" {
			entryIDs[e.To] = true
		}
	}
	frames := make([]Frame, 0, len(rows))
	gp := make([][]float64, 0, len(rows))
	for i, r := range rows {
		t := float64(i)
		nodes := map[string]NodeState{"gen": {State: "up"}}
		sat := r.Goodput < 0.5 || (o.SLOMS > 0 && r.P99MS > o.SLOMS)
		for id := range entryIDs {
			st := "up"
			if sat {
				st = "saturated"
			}
			nodes[id] = NodeState{State: st}
		}
		edges := map[string]EdgeState{}
		nEntry := float64(len(entryIDs))
		if nEntry == 0 {
			nEntry = 1
		}
		for _, e := range top.Edges {
			if e.From == "gen" {
				flow := round3(r.OfferedRPS / nEntry)
				lat := round3(r.P50MS)
				errp := round3(100 * (1 - clamp01(r.Goodput)))
				edges[e.From+"->"+e.To] = EdgeState{Flow: &flow, LatencyMS: &lat, ErrPct: &errp}
			} else {
				flow := round3(r.CompletedRPS)
				edges[e.From+"->"+e.To] = EdgeState{Flow: &flow}
			}
		}
		frames = append(frames, Frame{T: t, Nodes: nodes, Edges: edges})
		gp = append(gp, []float64{t, round3(clamp01(r.Goodput))})
	}
	w := InferWindows(len(rows))
	events := []Event{
		{T: w.WarmupEnd, Kind: "baseline_window", BandEndT: w.BaselineEnd, Label: "baseline window"},
		{T: w.BaselineEnd, Kind: "trigger_on", BandEndT: w.TriggerEnd, Label: "trigger window"},
		{T: w.TriggerEnd, Kind: "trigger_off", BandEndT: w.RecoveryEnd, Label: "recovery window"},
	}
	trig := meanOffered(rows, w.BaselineEnd, w.TriggerEnd)
	rec := meanOffered(rows, w.TriggerEnd, w.RecoveryEnd)
	base := meanOffered(rows, w.WarmupEnd, w.BaselineEnd)
	if trig > 0 {
		held := math.Abs(rec-trig)/trig < 0.1 && math.Abs(base-trig)/trig < 0.1
		label := fmt.Sprintf("offered load %.0f rps in trigger window, %.0f rps in recovery window", trig, rec)
		if o.BaselineRPS > 0 {
			label += fmt.Sprintf(" (%.2fx of the %.0f rps baseline run)", trig/o.BaselineRPS, o.BaselineRPS)
		}
		if held {
			label += "; load was held constant across all windows"
		}
		events = append(events, Event{T: 0, Kind: "load_note", Label: label})
	}
	return &Bundle{
		Version: 1, RunID: o.RunID, Topology: top, TickHz: 1,
		Frames: frames, Goodput: gp, Events: events,
	}
}

func meanOffered(rows []AggTick, a, b float64) float64 {
	var s float64
	n := 0
	for i, r := range rows {
		if float64(i) >= a && float64(i) < b {
			s += r.OfferedRPS
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return s / float64(n)
}

func clamp01(x float64) float64 {
	if x < 0 {
		return 0
	}
	if x > 1 {
		return 1
	}
	return x
}

func round3(x float64) float64 { return math.Round(x*1000) / 1000 }
