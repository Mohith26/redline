package levers

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"time"
)

// L12LBPolicy reloads rl-lb's configuration via its control endpoint (SPEC L12).
//
// We POST the new Config JSON to env.LBControlURL + /config. Revert restores
// the previous config captured on Apply via GET /_lb/stats (policy only) and
// the known previous upstreams passed by the caller through PreviousConfig.
// If PreviousConfig is nil Revert is a no-op (the caller can choose to leave
// the new policy in place).
type L12LBPolicy struct {
	baseState
	// NewConfig is the JSON blob to POST.
	NewConfig []byte
	// PreviousConfig, if set, is POSTed on Revert.
	PreviousConfig []byte
}

func (l *L12LBPolicy) ID() string   { return "L12" }
func (l *L12LBPolicy) Name() string { return "lb_policy" }

func (l *L12LBPolicy) Apply(ctx context.Context, env *Env) error {
	if env.LBControlURL == "" {
		return fmt.Errorf("L12: env.LBControlURL required")
	}
	if len(l.NewConfig) == 0 {
		return fmt.Errorf("L12: NewConfig required")
	}
	if err := postConfig(ctx, env.LBControlURL, l.NewConfig); err != nil {
		return err
	}
	return l.markApplied()
}

func (l *L12LBPolicy) Revert(ctx context.Context, env *Env) error {
	if !l.clearApplied() {
		return nil
	}
	if env == nil || env.LBControlURL == "" || len(l.PreviousConfig) == 0 {
		return nil
	}
	return postConfig(ctx, env.LBControlURL, l.PreviousConfig)
}

func postConfig(ctx context.Context, base string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/config", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("L12 POST /config: %s: %s", resp.Status, string(b))
	}
	return nil
}

