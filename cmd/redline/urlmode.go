// urlmode.go wires Section 6.5 URL mode and the --budget flag into
// `redline run`.
//
// URL mode is traffic only and needs proof of ownership:
//
//	redline run https://svc.example.com --ownership-token <tok> [--max-rps N --i-own-this]
//
// Without a token Redline prints a fresh challenge and refuses. With one, it
// verifies the DNS TXT record or the well-known file (internal/safety), clamps
// every rate to the resolved cap (50 RPS default, up to 500 with
// --i-own-this), refuses a plan longer than 15 minutes, and runs rl-load with
// its own --url-mode guard (which re-verifies ownership and aborts after 30 s
// of more than 50% errors). Only the load lever (L1) is used; no container,
// network, or infrastructure lever is reachable from this path.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/safety"
	"github.com/Mohith26/redline/internal/types"
)

// budgetSpec is the --budget value: experiment runs and LLM tokens.
type budgetSpec struct {
	Runs   int `json:"runs"`
	Tokens int `json:"tokens"`
}

// parseBudget parses --budget. Accepted forms: "N" (runs), "runs=N",
// "tokens=M", "runs=N,tokens=M" (any order; "llm_tokens" is an alias of
// tokens). Keys not named keep the values in def.
func parseBudget(s string, def budgetSpec) (budgetSpec, error) {
	b := def
	s = strings.TrimSpace(s)
	if s == "" {
		return b, nil
	}
	if n, err := strconv.Atoi(s); err == nil {
		if n <= 0 {
			return b, fmt.Errorf("--budget %q: runs must be positive", s)
		}
		b.Runs = n
		return b, nil
	}
	for _, part := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			return b, fmt.Errorf("--budget %q: expected runs=N,tokens=M", s)
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 0 {
			return b, fmt.Errorf("--budget %q: %q is not a non-negative integer", s, v)
		}
		switch strings.TrimSpace(k) {
		case "runs":
			if n == 0 {
				return b, fmt.Errorf("--budget %q: runs must be positive", s)
			}
			b.Runs = n
		case "tokens", "llm_tokens":
			b.Tokens = n
		default:
			return b, fmt.Errorf("--budget %q: unknown key %q (use runs, tokens)", s, k)
		}
	}
	return b, nil
}

// budgetReport is written to runs/<inv>/budget.json at the end of a run.
type budgetReport struct {
	InvestigationID string `json:"investigation_id"`
	Limit           struct {
		Runs   int `json:"runs"`
		Tokens int `json:"tokens"`
	} `json:"limit"`
	Used struct {
		Runs     int `json:"runs"`
		Tokens   int `json:"tokens"`
		LLMCalls int `json:"llm_calls"`
	} `json:"used"`
	RunsExhausted   bool   `json:"runs_exhausted"`
	TokensExhausted bool   `json:"tokens_exhausted"`
	FinalState      string `json:"final_state,omitempty"`
}

// reportBudget prints and writes the budget limits and usage.
func (rc *runCtx) reportBudget(final string) {
	var r budgetReport
	r.InvestigationID = rc.invID
	r.Limit.Runs, r.Limit.Tokens = rc.runBudget, rc.tokenBudget
	r.Used.Runs, r.Used.Tokens, r.Used.LLMCalls = rc.runsUsed, rc.llmTokens, rc.llmCalls
	r.RunsExhausted = rc.runBudget > 0 && rc.runsUsed >= rc.runBudget
	r.TokensExhausted = rc.tokenBudget > 0 && rc.llmTokens >= rc.tokenBudget
	r.FinalState = final
	tok := "no cap"
	if rc.tokenBudget > 0 {
		tok = strconv.Itoa(rc.tokenBudget)
	}
	fmt.Printf("redline: budget used runs=%d/%d tokens=%d/%s llm_calls=%d\n", rc.runsUsed, rc.runBudget, rc.llmTokens, tok, rc.llmCalls)
	_ = writeJSON(filepath.Join(rc.runsDir, "budget.json"), r)
}

// recordBudget stores the effective budget and seed on the investigation row.
func (rc *runCtx) recordBudget(ctx context.Context) error {
	bb, _ := json.Marshal(types.Budget{Runs: rc.runBudget, LLMTokens: rc.tokenBudget})
	return rc.store.UpdateBudgetSeed(ctx, rc.invID, string(bb), rc.seed)
}

// urlModeOpts are the URL-mode inputs from the CLI (or the MCP server).
type urlModeOpts struct {
	RunsDir        string
	OwnershipToken string
	MaxRPS         float64
	IOwnThis       bool
	BaselineRPS    float64 // 0: a quarter of the cap
	SLOMS          int
	Runs           int // experiment budget (load steps)
	Thresholds     judge.Thresholds
	// Verifier and Phases are test hooks; zero values mean the system
	// resolver over https (http too for loopback hosts) and the fast profile.
	Verifier safety.Verifier
	Phases   loadPhases
	// RLLoadOwnershipCheck passes --url-mode to rl-load so it re-verifies
	// ownership and enforces the runtime guard itself. Always true from the
	// CLI.
	RLLoadGuard bool
}

// urlModeExperiment is one measured load step in URL mode.
type urlModeExperiment struct {
	N           int     `json:"n"`
	BaselineRPS float64 `json:"baseline_rps"`
	TriggerRPS  float64 `json:"trigger_rps"`
	LoadMult    float64 `json:"load_multiplier"`
	Verdict     string  `json:"verdict"`
	Reason      string  `json:"reason,omitempty"`
	G0          float64 `json:"g0"`
	MinTrigger  float64 `json:"g_min_trigger"`
	Ticks       int     `json:"ticks"`
	MaxOffered  float64 `json:"max_offered_rps"`
}

// urlModeResult is runs/<inv>/urlmode.json.
type urlModeResult struct {
	InvestigationID string              `json:"investigation_id"`
	Target          string              `json:"target"`
	Mode            string              `json:"mode"`
	Proof           safety.Proof        `json:"proof"`
	Limits          safety.Limits       `json:"limits"`
	LeversAllowed   []string            `json:"levers_allowed"`
	Budget          budgetSpec          `json:"budget"`
	PlannedS        int                 `json:"planned_s"`
	Experiments     []urlModeExperiment `json:"experiments"`
	Edge            *float64            `json:"edge_load_multiplier,omitempty"`
	Thresholds      judge.Thresholds    `json:"thresholds"`
	Note            string              `json:"note"`
}

// urlLoadLadder is the L1 surge ladder URL mode walks (multipliers of the
// baseline rate), clamped to the cap.
var urlLoadLadder = []float64{1.5, 2, 3, 4}

// runURLMode runs a traffic-only investigation against an owned URL.
func runURLMode(ctx context.Context, rawURL string, o urlModeOpts) (*urlModeResult, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("URL mode: %q is not an http(s) URL", rawURL)
	}
	lim, err := safety.ResolveLimits(o.MaxRPS, o.IOwnThis)
	if err != nil {
		return nil, fmt.Errorf("URL mode refused: %w", err)
	}
	if o.OwnershipToken == "" {
		tok, terr := safety.NewChallengeToken()
		if terr != nil {
			return nil, terr
		}
		return nil, fmt.Errorf("URL mode refused: no proof of ownership. Publish this token, then rerun with --ownership-token %s\n%s", tok, safety.ChallengeInstructions(u.Host, tok))
	}
	proof, err := safety.VerifyOwnership(ctx, u.Host, o.OwnershipToken, o.Verifier)
	if err != nil {
		return nil, fmt.Errorf("URL mode refused: %w", err)
	}
	ph := o.Phases
	if ph.total() == 0 {
		ph = checkPhases
	}
	base := o.BaselineRPS
	if base <= 0 {
		base = lim.MaxRPS / 4
	}
	if base < 1 {
		base = 1
	}
	base = lim.ClampRate(base)
	// Plan: distinct clamped surge rates, up to the run budget.
	var mults []float64
	seen := map[string]bool{}
	for _, m := range urlLoadLadder {
		r := lim.ClampRate(base * m)
		k := fmt.Sprintf("%.3f", r)
		if r <= base || seen[k] {
			continue
		}
		seen[k] = true
		mults = append(mults, r/base)
	}
	if len(mults) == 0 {
		mults = []float64{1} // base is already at the cap: one steady run
	}
	if o.Runs > 0 && len(mults) > o.Runs {
		mults = mults[:o.Runs]
	}
	planned := len(mults) * (ph.total() + 5)
	peak := base * mults[len(mults)-1]
	if err := lim.CheckPlan(peak, time.Duration(planned)*time.Second); err != nil {
		return nil, fmt.Errorf("URL mode refused: %w", err)
	}
	invID := newInvID()
	dir := filepath.Join(o.RunsDir, invID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	res := &urlModeResult{
		InvestigationID: invID, Target: rawURL, Mode: "url", Proof: proof, Limits: lim,
		LeversAllowed: []string{"L1 load"}, Budget: budgetSpec{Runs: len(mults)}, PlannedS: planned,
		Thresholds: o.Thresholds,
		Note:       "traffic only (Section 6.5): no infrastructure levers; every rate clamped to the cap; rl-load enforces the runtime guard",
	}
	fmt.Printf("redline: investigation=%s target=%s mode=url\n", invID, rawURL)
	fmt.Printf("redline: ownership of %s proven via %s (%s); cap %.0f RPS, %s max; baseline %.1f RPS; %d load step(s)\n",
		proof.Host, proof.Method, proof.Where, lim.MaxRPS, lim.MaxDuration, base, len(mults))
	deadline := time.Now().Add(lim.MaxDuration)
	rctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var runErr error
	for i, m := range mults {
		var extra []string
		if o.RLLoadGuard {
			extra = []string{"--url-mode", "--ownership-token", o.OwnershipToken,
				"--max-rps", strconv.FormatFloat(lim.MaxRPS, 'f', -1, 64)}
			if o.IOwnThis {
				extra = append(extra, "--i-own-this")
			}
		}
		v, ticks, err := runLoadExperiment(rctx, loadExperiment{
			Base: strings.TrimRight(rawURL, "/"), BaselineRPS: base, LoadMult: m, SLOMS: o.SLOMS, Phases: ph, ExtraArgs: extra,
		}, o.Thresholds)
		if err != nil {
			runErr = fmt.Errorf("URL mode load step %d: %w", i+1, err)
			break
		}
		maxOff := 0.0
		for _, t := range ticks {
			if t.OfferedRPS > maxOff {
				maxOff = t.OfferedRPS
			}
		}
		e := urlModeExperiment{N: i + 1, BaselineRPS: base, TriggerRPS: base * m, LoadMult: m,
			Verdict: string(v.Class), Reason: v.Reason, G0: v.Metrics.G0, MinTrigger: v.Metrics.MinGTrigger,
			Ticks: len(ticks), MaxOffered: maxOff}
		res.Experiments = append(res.Experiments, e)
		fmt.Printf("[URL] step %d: %.1f -> %.1f RPS (x%.2f): %s\n", e.N, base, e.TriggerRPS, m, e.Verdict)
		if v.Class != judge.Stable && v.Class != judge.Inconclusive {
			mm := m
			res.Edge = &mm
			break
		}
	}
	if err := writeJSON(filepath.Join(dir, "urlmode.json"), res); err != nil {
		return res, err
	}
	fmt.Printf("redline: url-mode result at %s\n", filepath.Join(dir, "urlmode.json"))
	return res, runErr
}

// errURLModeFlags is returned when URL-mode flags are given for a local target.
var errURLModeFlags = errors.New("--ownership-token, --max-rps, and --i-own-this apply only to URL targets")
