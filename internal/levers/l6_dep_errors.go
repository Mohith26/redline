package levers

import (
	"context"
	"fmt"
)

// L6DepErrors injects errors on a dependency edge via toxiproxy (SPEC L6).
//
// Toxiproxy does not have an "HTTP 500" toxic; the closest primitives are
// `reset_peer` (close the connection immediately) and `timeout` (sink the
// bytes and never respond). We default to `reset_peer` which produces a loud
// read error on the client. The toxicity attribute (0..1) is the probability
// the toxic fires per connection.
type L6DepErrors struct {
	baseState
	Proxy     string
	Pct       float64 // 0..100 (percent)
	Mode      string  // "reset_peer" or "timeout"; default reset_peer
	TimeoutMS int     // only for Mode=timeout
}

func (l *L6DepErrors) ID() string   { return "L6" }
func (l *L6DepErrors) Name() string { return "dep_errors" }

func (l *L6DepErrors) Apply(ctx context.Context, env *Env) error {
	if l.Proxy == "" {
		return fmt.Errorf("L6: Proxy required")
	}
	if env.Toxiproxy == "" {
		return fmt.Errorf("L6: env.Toxiproxy URL required")
	}
	if l.Pct < 0 || l.Pct > 100 {
		return &rangeErr{"L6.Pct", l.Pct, 0, 100}
	}
	mode := l.Mode
	if mode == "" {
		mode = "reset_peer"
	}
	if mode != "reset_peer" && mode != "timeout" {
		return fmt.Errorf("L6: Mode must be reset_peer or timeout, got %q", mode)
	}
	t := toxic{
		Name:     "rl-errors-" + l.Proxy,
		Type:     mode,
		Stream:   "downstream",
		Toxicity: l.Pct / 100.0,
	}
	if mode == "timeout" {
		if l.TimeoutMS <= 0 {
			l.TimeoutMS = 1000
		}
		t.Attributes = map[string]any{"timeout": l.TimeoutMS}
	} else {
		t.Attributes = map[string]any{"timeout": 0}
	}
	c := newToxiClient(env.Toxiproxy)
	if err := c.addToxic(ctx, l.Proxy, t); err != nil {
		return err
	}
	return l.markApplied()
}

func (l *L6DepErrors) Revert(ctx context.Context, env *Env) error {
	if !l.clearApplied() {
		return nil
	}
	if env == nil || env.Toxiproxy == "" {
		return nil
	}
	c := newToxiClient(env.Toxiproxy)
	_ = c.removeToxic(ctx, l.Proxy, "rl-errors-"+l.Proxy)
	return nil
}
