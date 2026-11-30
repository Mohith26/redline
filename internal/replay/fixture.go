package replay

import "math"

// DemoBundle returns a 30 second synthetic bundle used as the sample
// "Watch a recorded investigation" and as fixture for unit + API tests.
// Topology: generator -> lb -> {replica-1,2,3} -> dependency.
// Event: one cache_flush at t=10 begins a trigger band ending at t=20.
// Goodput: starts at 1.0, collapses when the trigger fires, slowly recovers.
func DemoBundle() *Bundle {
	const (
		durationS = 30.0
		tickHz    = 1.0
		flushAt   = 10.0
		flushEnd  = 20.0
	)
	nodes := []Node{
		{ID: "gen", Service: "rl-load", Role: "generator", X: 0.05, Y: 0.5},
		{ID: "lb", Service: "rl-lb", Role: "lb", X: 0.25, Y: 0.5},
		{ID: "r1", Service: "gateway", Role: "replica", X: 0.55, Y: 0.25},
		{ID: "r2", Service: "gateway", Role: "replica", X: 0.55, Y: 0.5},
		{ID: "r3", Service: "gateway", Role: "replica", X: 0.55, Y: 0.75},
		{ID: "dep", Service: "mailbox", Role: "dependency", X: 0.85, Y: 0.5},
	}
	edges := []Edge{
		{From: "gen", To: "lb", Proto: "http"},
		{From: "lb", To: "r1", Proto: "http"},
		{From: "lb", To: "r2", Proto: "http"},
		{From: "lb", To: "r3", Proto: "http"},
		{From: "r1", To: "dep", Proto: "http"},
		{From: "r2", To: "dep", Proto: "http"},
		{From: "r3", To: "dep", Proto: "http"},
	}
	ticks := int(durationS*tickHz) + 1
	frames := make([]Frame, 0, ticks)
	goodput := make([][]float64, 0, ticks)
	for i := 0; i < ticks; i++ {
		t := float64(i) / tickHz
		g := goodputAt(t, flushAt, flushEnd)
		// Shared CPU and inflight numbers are rough proxies the UI uses
		// for node coloring. They do not need to be physically consistent.
		cpuBase := 0.35 + (1.0-g)*0.5
		nodeStates := map[string]NodeState{}
		for _, n := range nodes {
			state := "up"
			cpu := cpuBase
			inflight := int(math.Round(10 + (1.0-g)*40))
			switch n.Role {
			case "replica":
				if t >= flushAt && t < flushEnd {
					state = "saturated"
					cpu = math.Min(cpu+0.25, 1.0)
				}
			case "dependency":
				if t >= flushAt && t < flushEnd {
					cpu = math.Min(cpu+0.3, 1.0)
				}
			}
			ns := NodeState{State: state}
			cpuV := cpu
			ns.CPU = &cpuV
			inV := inflight
			ns.Inflight = &inV
			nodeStates[n.ID] = ns
		}
		edgeStates := map[string]EdgeState{}
		for _, e := range edges {
			flow := g
			lat := 20 + (1.0-g)*180
			errPct := math.Max(0, (1.0-g)*0.4)
			if t >= flushAt && t < flushEnd && e.To == "dep" {
				flow *= 0.5
				lat += 120
			}
			flowV := flow
			latV := lat
			errV := errPct
			edgeStates[e.From+"->"+e.To] = EdgeState{
				Flow:      &flowV,
				LatencyMS: &latV,
				ErrPct:    &errV,
			}
		}
		frames = append(frames, Frame{T: t, Nodes: nodeStates, Edges: edgeStates})
		goodput = append(goodput, []float64{t, g})
	}
	events := []Event{
		{T: flushAt, Kind: "cache_flush", BandEndT: flushEnd, Label: "cache flush trigger"},
		{T: flushAt, Kind: "trigger_on", BandEndT: flushEnd, Label: "trigger window"},
		{T: flushEnd, Kind: "trigger_off", Label: "trigger removed"},
	}
	return &Bundle{
		Version:  1,
		RunID:    "demo",
		Topology: Topology{Nodes: nodes, Edges: edges},
		TickHz:   tickHz,
		Frames:   frames,
		Goodput:  goodput,
		Events:   events,
	}
}

// goodputAt returns a goodput fraction in [0,1] for time t.
// Baseline is 1.0. During the trigger band (flushAt..flushEnd) it
// collapses toward 0.25. After the trigger it stays depressed until
// a slow recovery curve brings it back toward 0.9 by the end.
func goodputAt(t, on, off float64) float64 {
	switch {
	case t < on:
		return 1.0
	case t < off:
		// linear drop from 0.9 to 0.25 across the trigger window
		p := (t - on) / (off - on)
		return 0.9 - 0.65*p
	default:
		// slow recovery; still below baseline at end of window
		p := (t - off) / (off) // 0..1 across a full window after
		if p > 1 {
			p = 1
		}
		return 0.25 + 0.65*p
	}
}
