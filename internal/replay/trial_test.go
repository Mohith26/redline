package replay

import (
	"bytes"
	"strings"
	"testing"
)

// The fixture under testdata/trialruns is a copy of a real engine run
// (sinkhole, Nov 30 2026, inv_20261130223029_52897): two trial documents
// exactly as cmd/redline wrote them.
const trialRun = "testdata/trialruns/inv_20261130223029_52897"

func TestTrialBundleFromRecordedLevers(t *testing.T) {
	tr, err := ReadTrial(trialRun + "/trials/006-trigger.json")
	if err != nil {
		t.Fatal(err)
	}
	if tr.Kind != "trigger" || !tr.TriggerOn || tr.Verdict.Class == "" {
		t.Fatalf("unexpected trial header: %+v", tr.Verdict)
	}
	b, ok := tr.Band()
	if !ok || b.Source != "lever events" {
		t.Fatalf("band from lever events expected, got %+v", b)
	}
	// The band ends come from recorded at_s values, not the protocol plan.
	var on, off float64 = -1, -1
	for _, e := range tr.Events {
		if e.AtS < tr.Protocol.VulnerableEnd-2 {
			continue
		}
		if (e.Action == "apply" || strings.HasPrefix(e.Detail, "surge")) && (on < 0 || e.AtS < on) {
			on = e.AtS
		}
		if e.Action == "revert" || strings.HasPrefix(e.Detail, "back to L") {
			off = e.AtS
		}
	}
	if b.On != on || b.Off != off {
		t.Fatalf("band %v..%v, events %v..%v", b.On, b.Off, on, off)
	}
	top, err := TopologyFromRunDir(trialRun)
	if err != nil {
		t.Fatal(err)
	}
	bundle := BuildFromTrial(top, tr, BuildOptions{RunID: "x"})
	if len(bundle.Frames) != len(tr.Ticks) || len(bundle.Goodput) != len(tr.Ticks) {
		t.Fatalf("frames %d ticks %d", len(bundle.Frames), len(tr.Ticks))
	}
	for i, g := range bundle.Goodput {
		if g[1] != round3(clamp01(tr.Ticks[i].Goodput)) {
			t.Fatalf("goodput %d differs", i)
		}
	}
	replicas := 0
	for _, n := range bundle.Topology.Nodes {
		if n.Role == "replica" {
			replicas++
		}
	}
	if replicas != len(tr.LB) {
		t.Fatalf("replicas %d, rl-lb upstreams %d", replicas, len(tr.LB))
	}
	// Per-replica flow equals rl-lb's recorded requests.
	k := "rl-lb->" + bundle.Topology.Nodes[2].ID
	ui := byNumIndex(tr, upstreamReplica(bundle.Topology.Nodes[2].ID))
	if f := bundle.Frames[10].Edges[k].Flow; f == nil || *f != round3(tr.LB[ui].Reqs[10]) {
		t.Fatalf("flow on %s not the recorded value", k)
	}
	var buf bytes.Buffer
	if err := Write(&buf, bundle); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(&buf); err != nil {
		t.Fatal(err)
	}
}

func byNumIndex(tr *Trial, n int) int {
	for i, u := range tr.LB {
		if upstreamReplica(u.Upstream) == n {
			return i
		}
	}
	return -1
}

func TestControlTrialHasNoTriggerBand(t *testing.T) {
	tr, err := ReadTrial(trialRun + "/trials/007-control.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tr.Band(); ok {
		t.Fatal("control trial must not have a trigger band")
	}
	top, _ := TopologyFromRunDir(trialRun)
	b := BuildFromTrial(top, tr, BuildOptions{RunID: "c"})
	for _, e := range b.Events {
		if e.Kind == "trigger_on" {
			t.Fatal("control bundle has a trigger band")
		}
	}
}

func TestCapacityLossGreysOnlyStarvedReplicas(t *testing.T) {
	tr := &Trial{TriggerOn: true, Protocol: TrialProtocol{WarmupEnd: 2, BaselineEnd: 4, VulnerableEnd: 6, TriggerEnd: 10, RecoveryEnd: 14},
		Events: []LeverEvent{{AtS: 6, ID: "L2", Name: "capacity_loss", Action: "apply", OK: true}, {AtS: 10, ID: "L2", Name: "capacity_loss", Action: "revert", OK: true}}}
	for i := 0; i < 14; i++ {
		tr.Ticks = append(tr.Ticks, TrialTick{T: float64(i), OfferedRPS: 100, Goodput: 1})
	}
	mk := func(dead bool) TrialUpstream {
		u := TrialUpstream{}
		for i := 0; i < 14; i++ {
			r := 50.0
			if dead && i >= 6 && i < 10 {
				r = 0
			}
			u.Reqs = append(u.Reqs, r)
			u.Errs = append(u.Errs, 0)
		}
		return u
	}
	a, b := mk(false), mk(true)
	a.Upstream, b.Upstream = "http://rl-x-gw-1:8080", "http://rl-x-gw-2:8080"
	tr.LB = []TrialUpstream{a, b}
	top := Topology{Nodes: []Node{{ID: "gen", Service: "rl-load", Role: "generator"}, {ID: "gw", Service: "gw", Role: "entry"}}, Edges: []Edge{{From: "gen", To: "gw"}}}
	bun := BuildFromTrial(top, tr, BuildOptions{RunID: "s"})
	if bun.Frames[7].Nodes["gw-2"].State != "hang" || bun.Frames[7].Nodes["gw-1"].State != "up" {
		t.Fatalf("frame 7: %+v", bun.Frames[7].Nodes)
	}
	if bun.Frames[12].Nodes["gw-2"].State != "up" {
		t.Fatalf("after revert gw-2 should be up: %+v", bun.Frames[12].Nodes)
	}
}
