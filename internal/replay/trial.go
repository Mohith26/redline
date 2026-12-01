package replay

// trial.go reads the per-trial documents the engine writes under
// runs/<inv>/trials/NNN-<kind>.json (cmd/redline trialFile) and turns one
// into a replay bundle. Everything in the bundle is copied from the trial
// document: per-second ticks from rl-load, per-replica request and error
// counts from rl-lb, lever actions with their recorded offsets, and OOM
// kills. Nothing is interpolated or invented; where the engine did not
// record something (per-replica CPU when replicas share a service name)
// the bundle leaves it out.

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// TrialTick mirrors judge.Tick (no JSON tags on the Go side, so field
// names are the Go names).
type TrialTick struct {
	T              float64
	OfferedRPS     float64
	CompletedRPS   float64
	Goodput        float64
	ErrorRate      float64
	P99MS          float64
	P50MS          float64
	ScheduleLagPct float64
	RetriesInFly   float64
	ReplicasUp     float64
}

// TrialContainer mirrors judge.ContainerSeries.
type TrialContainer struct {
	Service       string
	Entry         bool
	CPUPct        []float64
	MemBytes      []float64
	MemLimitBytes float64
	CPULimitCores float64
}

// TrialUpstream mirrors judge.UpstreamSeries: per-second rl-lb requests and
// errors per upstream, aligned to tick indexes.
type TrialUpstream struct {
	Upstream string    `json:"upstream"`
	Reqs     []float64 `json:"reqs"`
	Errs     []float64 `json:"errs"`
}

// LeverEvent mirrors cmd/redline leverEvent.
type LeverEvent struct {
	AtS    float64 `json:"at_s"`
	Wall   string  `json:"wall_time,omitempty"`
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Action string  `json:"action"`
	OK     bool    `json:"ok"`
	Detail string  `json:"detail,omitempty"`
	Error  string  `json:"error,omitempty"`
}

// SignalResult mirrors judge.SignalResult (Section 8.4).
type SignalResult struct {
	Signal string `json:"signal"`
	Seen   bool   `json:"seen"`
	Detail string `json:"detail"`
}

// OOMEvent mirrors cmd/redline oomEvent.
type OOMEvent struct {
	AtUnix    int64  `json:"at_unix"`
	Container string `json:"container"`
	Service   string `json:"service"`
	Infra     bool   `json:"infra"`
}

// TrialVerdict mirrors judge.Verdict.
type TrialVerdict struct {
	Class      string             `json:"Class"`
	Reason     string             `json:"Reason"`
	Thresholds map[string]float64 `json:"Thresholds"`
	Metrics    map[string]any     `json:"Metrics"`
}

// TrialProtocol mirrors judge.Protocol.
type TrialProtocol struct {
	WarmupEnd       float64
	BaselineEnd     float64
	VulnerableEnd   float64
	TriggerEnd      float64
	RecoveryEnd     float64
	HysteresisStart float64
	HysteresisEnd   float64
	LoadMultiplier  float64
	RecoveryTailS   float64
	HysteresisTailS float64
}

// Trial is one trial document.
type Trial struct {
	N             int              `json:"n"`
	Kind          string           `json:"kind"`
	HypothesisID  string           `json:"hypothesis_id"`
	Seed          int64            `json:"seed"`
	TriggerOn     bool             `json:"trigger_on"`
	Surge         float64          `json:"surge"`
	LoadL         float64          `json:"load_L"`
	StartedAt     string           `json:"started_at"`
	LoadT0        string           `json:"load_t0"`
	TriggerS      int              `json:"trigger_s"`
	Trigger       json.RawMessage  `json:"trigger,omitempty"`
	Env           json.RawMessage  `json:"env,omitempty"`
	Verdict       TrialVerdict     `json:"verdict"`
	Signals       []SignalResult   `json:"signals,omitempty"`
	Events        []LeverEvent     `json:"events"`
	WallS         float64          `json:"wall_s"`
	Hysteresis    bool             `json:"hysteresis_probe"`
	EntryRestarts int              `json:"entry_restarts"`
	OOMs          []OOMEvent       `json:"oom_events,omitempty"`
	Protocol      TrialProtocol    `json:"protocol"`
	Ticks         []TrialTick      `json:"ticks"`
	Containers    []TrialContainer `json:"containers"`
	LB            []TrialUpstream  `json:"lb_upstreams,omitempty"`
}

// ReadTrial parses a trial document.
func ReadTrial(path string) (*Trial, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var t Trial
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, fmt.Errorf("replay: trial %s: %w", path, err)
	}
	return &t, nil
}

// Rows converts the trial's ticks into agg rows so Stats applies.
func (t *Trial) Rows() []AggTick {
	out := make([]AggTick, 0, len(t.Ticks))
	for _, k := range t.Ticks {
		out = append(out, AggTick{OfferedRPS: k.OfferedRPS, CompletedRPS: k.CompletedRPS, Goodput: k.Goodput,
			P50MS: k.P50MS, P99MS: k.P99MS, RetriesInFly: k.RetriesInFly, ScheduleLagPct: k.ScheduleLagPct})
	}
	return out
}

// InfraOOM reports whether Redline's own infrastructure (load balancer,
// ingress, fault proxy) was OOM-killed during the trial. Such a trial is
// invalid evidence, not a finding.
func (t *Trial) InfraOOM() bool {
	for _, o := range t.OOMs {
		if o.Infra {
			return true
		}
	}
	return false
}

// TriggerBand is the interval the trigger was actually on, from the
// recorded lever actions (offsets from the start of the load stream).
type TriggerBand struct {
	On     float64  `json:"on_s"`
	Off    float64  `json:"off_s"`
	Levers []string `json:"levers"`
	// Source is "lever events" when both ends come from recorded actions,
	// "protocol" when the engine recorded no trigger action (the band is the
	// planned window).
	Source string `json:"source"`
}

// isEnvApply reports whether a lever event belongs to the environment set
// up before the trigger (applied in the first second of the stream).
func (t *Trial) triggerStart() float64 {
	if t.Protocol.VulnerableEnd > 0 {
		return t.Protocol.VulnerableEnd
	}
	return t.Protocol.BaselineEnd
}

// Band returns the recorded trigger band, or ok=false for a trial whose
// trigger was off (controls, baselines).
func (t *Trial) Band() (TriggerBand, bool) {
	if !t.TriggerOn {
		return TriggerBand{}, false
	}
	ts := t.triggerStart()
	b := TriggerBand{On: -1, Off: -1}
	seen := map[string]bool{}
	for _, e := range t.Events {
		if e.AtS < ts-2 || !e.OK {
			continue
		}
		if strings.HasPrefix(e.Detail, "hysteresis") {
			continue
		}
		on := e.Action == "apply" || (e.Action == "rate" && strings.HasPrefix(e.Detail, "surge"))
		off := e.Action == "revert" || (e.Action == "rate" && strings.HasPrefix(e.Detail, "back to L"))
		if on {
			if b.On < 0 || e.AtS < b.On {
				b.On = e.AtS
			}
			lbl := e.ID + " " + e.Name
			if e.Action == "rate" {
				lbl = e.ID + " " + e.Detail
			}
			if !seen[lbl] {
				seen[lbl] = true
				b.Levers = append(b.Levers, lbl)
			}
		}
		if off && e.AtS > b.Off {
			b.Off = e.AtS
		}
	}
	switch {
	case b.On >= 0 && b.Off > b.On:
		b.Source = "lever events"
	case b.On >= 0:
		// Trigger applied but no revert recorded (for example a restart wave
		// has nothing to revert): the planned end of the trigger window.
		b.Off = t.Protocol.TriggerEnd
		b.Source = "lever events (end from protocol)"
	default:
		b.On, b.Off = ts, t.Protocol.TriggerEnd
		b.Source = "protocol"
	}
	return b, true
}

var upstreamNumRe = regexp.MustCompile(`-(\d+)(?::\d+)?/?$`)

// upstreamReplica returns the replica number in an rl-lb upstream URL such
// as http://rl-inv_x-gateway-3:8080, or 0.
func upstreamReplica(u string) int {
	m := upstreamNumRe.FindStringSubmatch(u)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// capacityWindows are the intervals during which a lever that takes
// replicas away (L2 capacity_loss, L9 restart_wave) was on.
func (t *Trial) capacityWindows(id string) [][2]float64 {
	var out [][2]float64
	start := -1.0
	for _, e := range t.Events {
		if e.ID != id {
			continue
		}
		switch {
		case e.Action == "apply" && e.OK:
			start = e.AtS
		case e.Action == "revert" && start >= 0:
			out = append(out, [2]float64{start, e.AtS})
			start = -1
		}
	}
	if start >= 0 {
		end := t.Protocol.TriggerEnd
		if end <= start {
			end = start + float64(t.TriggerS)
		}
		out = append(out, [2]float64{start, end})
	}
	return out
}

func inWindows(ws [][2]float64, x float64) bool {
	for _, w := range ws {
		if x >= w[0]-0.5 && x <= w[1]+0.5 {
			return true
		}
	}
	return false
}

// TopologyForTrial adapts a run-directory topology to what the trial
// measured: if rl-lb reported N upstreams for the entry service and the
// topology shows fewer replicas, the entry is expanded into N replica
// nodes behind an rl-lb node, so per-replica traffic can be drawn.
func TopologyForTrial(top Topology, t *Trial) Topology {
	if len(t.LB) == 0 {
		return top
	}
	entrySvc := ""
	for _, e := range top.Edges {
		if e.From == "gen" {
			for _, n := range top.Nodes {
				if n.ID == e.To {
					entrySvc = n.Service
				}
			}
		}
	}
	if entrySvc == "" {
		return top
	}
	nums := []int{}
	for _, u := range t.LB {
		if n := upstreamReplica(u.Upstream); n > 0 {
			nums = append(nums, n)
		}
	}
	if len(nums) == 0 {
		return top
	}
	sort.Ints(nums)
	out := Topology{}
	out.Nodes = append(out.Nodes, Node{ID: "gen", Service: "rl-load", Role: "generator"}, Node{ID: "rl-lb", Service: "rl-lb", Role: "lb"})
	replicaIDs := []string{}
	for _, n := range nums {
		id := fmt.Sprintf("%s-%d", entrySvc, n)
		replicaIDs = append(replicaIDs, id)
		out.Nodes = append(out.Nodes, Node{ID: id, Service: entrySvc, Role: "replica"})
	}
	isEntryNode := map[string]bool{}
	for _, n := range top.Nodes {
		if n.Service == entrySvc {
			isEntryNode[n.ID] = true
			continue
		}
		if n.ID == "gen" || n.ID == "rl-lb" {
			continue
		}
		out.Nodes = append(out.Nodes, Node{ID: n.ID, Service: n.Service, Role: n.Role})
	}
	out.Edges = append(out.Edges, Edge{From: "gen", To: "rl-lb", Proto: "http"})
	for _, id := range replicaIDs {
		out.Edges = append(out.Edges, Edge{From: "rl-lb", To: id, Proto: "http"})
	}
	seen := map[string]bool{}
	for _, e := range top.Edges {
		if e.From == "gen" {
			continue
		}
		froms := []string{e.From}
		if isEntryNode[e.From] {
			froms = replicaIDs
		}
		tos := []string{e.To}
		if isEntryNode[e.To] {
			tos = replicaIDs
		}
		for _, a := range froms {
			for _, b := range tos {
				k := a + "->" + b
				if a == b || seen[k] {
					continue
				}
				seen[k] = true
				out.Edges = append(out.Edges, Edge{From: a, To: b, Proto: e.Proto})
			}
		}
	}
	// A node with no edge that the trial measured nothing for (no
	// container stats) is a service-map guess with no data behind it.
	measured := map[string]bool{}
	for _, c := range t.Containers {
		measured[c.Service] = true
	}
	linked := map[string]bool{}
	for _, e := range out.Edges {
		linked[e.From], linked[e.To] = true, true
	}
	kept := out.Nodes[:0]
	for _, n := range out.Nodes {
		if linked[n.ID] || measured[n.Service] {
			kept = append(kept, n)
		}
	}
	out.Nodes = kept
	layout(&out)
	return out
}

// BuildFromTrial turns one trial document into a replay bundle.
//
// What each field means:
//   - goodput[t] is rl-load's goodput (2xx within SLO / offered) for tick t.
//   - gen->rl-lb (or gen->entry) carries offered rps, p50 latency, and
//     100*(1-goodput) as err_pct.
//   - rl-lb->replica-k carries rl-lb's measured requests and error share
//     for that upstream in tick t.
//   - a replica is "hang" when L2 capacity_loss was on at t (or "restart"
//     when L9 restart_wave was) AND rl-lb measured it serving nothing or
//     failing at least half its requests; both conditions come from the
//     record.
//   - the entry tier is "saturated" when goodput < 0.5.
//   - a service whose single container reported CPU gets cpu (percent).
//   - events: protocol windows as bands; the trigger band from recorded
//     lever actions; each env lever application; OOM kills; the hysteresis
//     probe if it ran.
func BuildFromTrial(top Topology, t *Trial, o BuildOptions) *Bundle {
	top = TopologyForTrial(top, t)
	hasLB := false
	byNum := map[int]int{}
	for i, u := range t.LB {
		if n := upstreamReplica(u.Upstream); n > 0 {
			byNum[n] = i
		}
	}
	for _, n := range top.Nodes {
		if n.ID == "rl-lb" {
			hasLB = true
		}
	}
	// Single-container services: CPU can be attributed unambiguously.
	svcCount := map[string]int{}
	for _, c := range t.Containers {
		svcCount[c.Service]++
	}
	cpuBySvc := map[string][]float64{}
	for _, c := range t.Containers {
		if svcCount[c.Service] == 1 {
			cpuBySvc[c.Service] = c.CPUPct
		}
	}
	capW, restartW := t.capacityWindows("L2"), t.capacityWindows("L9")
	entryIDs := map[string]bool{}
	for _, e := range top.Edges {
		if e.From == "gen" || e.From == "rl-lb" {
			entryIDs[e.To] = true
		}
	}
	delete(entryIDs, "rl-lb")
	frames := make([]Frame, 0, len(t.Ticks))
	gp := make([][]float64, 0, len(t.Ticks))
	for i, k := range t.Ticks {
		tt := float64(i)
		nodes := map[string]NodeState{"gen": {State: "up"}}
		if hasLB {
			nodes["rl-lb"] = NodeState{State: "up"}
		}
		sat := k.Goodput < 0.5
		var totalReqs float64
		for _, u := range t.LB {
			if i < len(u.Reqs) {
				totalReqs += u.Reqs[i]
			}
		}
		edges := map[string]EdgeState{}
		for _, n := range top.Nodes {
			if n.ID == "gen" || n.ID == "rl-lb" {
				continue
			}
			st := NodeState{State: "up"}
			if entryIDs[n.ID] && sat {
				st.State = "saturated"
			}
			if n.Role == "replica" {
				num := upstreamReplica(n.ID)
				if ui, ok := byNum[num]; ok && i < len(t.LB[ui].Reqs) {
					r, e := t.LB[ui].Reqs[i], 0.0
					if i < len(t.LB[ui].Errs) {
						e = t.LB[ui].Errs[i]
					}
					starved := (r == 0 && totalReqs > 0) || (r > 0 && e/r >= 0.5)
					switch {
					case starved && inWindows(capW, tt):
						st.State = "hang"
					case starved && inWindows(restartW, tt):
						st.State = "restart"
					}
					flow := round3(r)
					errp := 0.0
					if r > 0 {
						errp = round3(100 * e / r)
					}
					edges["rl-lb->"+n.ID] = EdgeState{Flow: &flow, ErrPct: &errp}
				}
			}
			if c, ok := cpuBySvc[n.Service]; ok && n.ID == n.Service && i < len(c) {
				v := math.Round(c[i]*10) / 10
				st.CPU = &v
			}
			nodes[n.ID] = st
		}
		lat := round3(k.P50MS)
		errp := round3(100 * (1 - clamp01(k.Goodput)))
		off := round3(k.OfferedRPS)
		for _, e := range top.Edges {
			key := e.From + "->" + e.To
			if _, done := edges[key]; done {
				continue
			}
			switch {
			case e.From == "gen" && hasLB:
				edges[key] = EdgeState{Flow: &off, LatencyMS: &lat, ErrPct: &errp}
			case e.From == "gen":
				n := float64(len(entryIDs))
				if n == 0 {
					n = 1
				}
				f := round3(k.OfferedRPS / n)
				edges[key] = EdgeState{Flow: &f, LatencyMS: &lat, ErrPct: &errp}
			default:
				f := round3(k.CompletedRPS)
				edges[key] = EdgeState{Flow: &f}
			}
		}
		frames = append(frames, Frame{T: tt, Nodes: nodes, Edges: edges})
		gp = append(gp, []float64{tt, round3(clamp01(k.Goodput))})
	}
	p := t.Protocol
	var events []Event
	if p.BaselineEnd > p.WarmupEnd {
		events = append(events, Event{T: p.WarmupEnd, Kind: "baseline_window", BandEndT: p.BaselineEnd, Label: "baseline window"})
	}
	if b, ok := t.Band(); ok {
		lbl := "trigger on"
		if len(b.Levers) > 0 {
			lbl = strings.Join(b.Levers, ", ")
		}
		if b.Source != "lever events" {
			lbl += " (" + b.Source + ")"
		}
		events = append(events, Event{T: b.On, Kind: "trigger_on", BandEndT: b.Off, Label: lbl})
		if p.RecoveryEnd > b.Off {
			events = append(events, Event{T: b.Off, Kind: "trigger_off", BandEndT: p.RecoveryEnd, Label: "trigger removed, recovery window"})
		}
	} else if p.RecoveryEnd > p.VulnerableEnd && p.VulnerableEnd > 0 {
		events = append(events, Event{T: p.VulnerableEnd, Kind: "control_window", BandEndT: p.RecoveryEnd, Label: "trigger off (control)"})
	}
	if p.HysteresisStart > 0 && p.HysteresisEnd > p.HysteresisStart {
		events = append(events, Event{T: p.HysteresisStart, Kind: "hysteresis_probe", BandEndT: p.HysteresisEnd, Label: "load dropped to 0.5x, then back"})
	}
	ts := t.triggerStart()
	for _, e := range t.Events {
		switch {
		case e.Action == "apply" && e.OK && e.AtS < ts-2:
			events = append(events, Event{T: e.AtS, Kind: "lever", Label: e.ID + " " + e.Name + " applied"})
		case e.Action == "rate" && e.OK && e.AtS < ts-2:
			events = append(events, Event{T: e.AtS, Kind: "lever", Label: e.ID + " " + e.Detail})
		case e.Action == "skip":
			events = append(events, Event{T: e.AtS, Kind: "lever_skip", Label: e.ID + " " + e.Name + " skipped: " + e.Detail})
		case !e.OK && e.Action != "skip":
			events = append(events, Event{T: e.AtS, Kind: "lever_error", Label: e.ID + " " + e.Name + " " + e.Action + " failed"})
		}
	}
	if t0, err := time.Parse(time.RFC3339Nano, t.LoadT0); err == nil {
		for _, oom := range t.OOMs {
			at := time.Unix(oom.AtUnix, 0).Sub(t0).Seconds()
			kind := "oom"
			if oom.Infra {
				kind = "oom_infra"
			}
			events = append(events, Event{T: math.Max(0, math.Round(at)), Kind: kind, Label: "OOM kill: " + oom.Service})
		}
	}
	if len(t.Ticks) > 0 {
		lbl := fmt.Sprintf("verdict %s: %s", t.Verdict.Class, t.Verdict.Reason)
		events = append(events, Event{T: 0, Kind: "verdict", Label: lbl})
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].T < events[j].T })
	return &Bundle{Version: 1, RunID: o.RunID, Topology: top, TickHz: 1, Frames: frames, Goodput: gp, Events: events}
}
