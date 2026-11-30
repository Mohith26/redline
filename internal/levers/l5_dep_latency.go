package levers

import (
	"context"
	"fmt"
)

// L5DepLatency adds latency to a dependency edge via toxiproxy (SPEC L5).
//
// The caller tells us which proxy name (the toxiproxy proxy that fronts the
// dependency) to toxic. The toxic is named "rl-latency-<proxy>" so revert is
// unambiguous even if other toxics exist.
type L5DepLatency struct {
	baseState
	Proxy     string // required: toxiproxy proxy name
	LatencyMS int    // 0..2000
	JitterMS  int    // 0..LatencyMS
}

func (l *L5DepLatency) ID() string   { return "L5" }
func (l *L5DepLatency) Name() string { return "dep_latency" }

func (l *L5DepLatency) Apply(ctx context.Context, env *Env) error {
	if l.Proxy == "" {
		return fmt.Errorf("L5: Proxy required")
	}
	if env.Toxiproxy == "" {
		return fmt.Errorf("L5: env.Toxiproxy URL required")
	}
	if l.LatencyMS < 0 || l.LatencyMS > 2000 {
		return &rangeErr{"L5.LatencyMS", l.LatencyMS, 0, 2000}
	}
	if l.JitterMS < 0 || l.JitterMS > l.LatencyMS {
		return &rangeErr{"L5.JitterMS", l.JitterMS, 0, l.LatencyMS}
	}
	c := newToxiClient(env.Toxiproxy)
	t := toxic{
		Name:   "rl-latency-" + l.Proxy,
		Type:   "latency",
		Stream: "downstream",
		Attributes: map[string]any{
			"latency": l.LatencyMS,
			"jitter":  l.JitterMS,
		},
	}
	if err := c.addToxic(ctx, l.Proxy, t); err != nil {
		return err
	}
	return l.markApplied()
}

func (l *L5DepLatency) Revert(ctx context.Context, env *Env) error {
	if !l.clearApplied() {
		return nil
	}
	if env == nil || env.Toxiproxy == "" {
		return nil
	}
	c := newToxiClient(env.Toxiproxy)
	_ = c.removeToxic(ctx, l.Proxy, "rl-latency-"+l.Proxy)
	return nil
}
