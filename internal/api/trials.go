package api

// trials.go reads the engine's per-trial layout (runs/<inv>/trials/NNN-<kind>.json
// plus the NNN-<kind>-a.jsonl rows rl-load streams while the trial runs) and
// the run-level ledgers the engine writes next to it (summary.json,
// llm_calls.json, test_outcomes.json, hypotheses.json, fix.json, verify.json,
// edge_trace.json, edge_map.json). Values are copied as recorded; anything
// absent stays absent.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Mohith26/redline/internal/replay"
)

// TrialMeta is the per-trial record shown next to each run: what the
// engine applied, when, and what the judge said.
type TrialMeta struct {
	N             int                   `json:"n"`
	Kind          string                `json:"kind"`
	HypothesisID  string                `json:"hypothesis_id"`
	Seed          int64                 `json:"seed"`
	TriggerOn     bool                  `json:"trigger_on"`
	Surge         float64               `json:"surge"`
	LoadL         float64               `json:"load_L"`
	TriggerS      int                   `json:"trigger_s"`
	Trigger       json.RawMessage       `json:"trigger,omitempty"`
	Env           json.RawMessage       `json:"env,omitempty"`
	Verdict       string                `json:"verdict"`
	Reason        string                `json:"reason"`
	Metrics       map[string]any        `json:"metrics,omitempty"`
	Signals       []replay.SignalResult `json:"signals,omitempty"`
	Events        []replay.LeverEvent   `json:"events"`
	OOMs          []replay.OOMEvent     `json:"oom_events,omitempty"`
	InfraInvalid  bool                  `json:"infra_invalid"`
	WallS         float64               `json:"wall_s"`
	Hysteresis    bool                  `json:"hysteresis_probe"`
	EntryRestarts int                   `json:"entry_restarts"`
	Band          *replay.TriggerBand   `json:"trigger_band,omitempty"`
	Replicas      int                   `json:"replicas,omitempty"`
	Protocol      *replay.TrialProtocol `json:"protocol,omitempty"`
	// Complete is false while the trial is still running (rows only).
	Complete bool `json:"complete"`
}

var trialFileRe = regexp.MustCompile(`^(\d{3})-([a-z_]+)\.json$`)
var trialAggRe = regexp.MustCompile(`^(\d{3})-([a-z_]+)-a\.jsonl$`)

func hasTrials(dir string) bool {
	m, _ := filepath.Glob(filepath.Join(dir, "trials", "*-a.jsonl"))
	if len(m) > 0 {
		return true
	}
	m, _ = filepath.Glob(filepath.Join(dir, "trials", "[0-9][0-9][0-9]-*.json"))
	return len(m) > 0
}

// loadTrialRuns lists the trials of an investigation in order. A finished
// trial is read from its document; a running one from its streamed rows.
func loadTrialRuns(dir string, created time.Time) []RunInfo {
	tdir := filepath.Join(dir, "trials")
	ents, err := os.ReadDir(tdir)
	if err != nil {
		return nil
	}
	type slot struct{ doc, agg string }
	slots := map[string]*slot{}
	var keys []string
	get := func(k string) *slot {
		if s, ok := slots[k]; ok {
			return s
		}
		s := &slot{}
		slots[k] = s
		keys = append(keys, k)
		return s
	}
	for _, e := range ents {
		n := e.Name()
		if m := trialFileRe.FindStringSubmatch(n); m != nil {
			get(m[1] + "-" + m[2]).doc = filepath.Join(tdir, n)
		} else if m := trialAggRe.FindStringSubmatch(n); m != nil {
			get(m[1] + "-" + m[2]).agg = filepath.Join(tdir, n)
		}
	}
	sort.Strings(keys)
	var out []RunInfo
	for _, k := range keys {
		s := slots[k]
		ri := RunInfo{ID: k, aggPath: s.agg, trialPath: s.doc}
		parts := strings.SplitN(k, "-", 2)
		n, _ := strconv.Atoi(parts[0])
		tm := &TrialMeta{N: n, Kind: parts[1]}
		if s.doc != "" {
			if t, err := replay.ReadTrial(s.doc); err == nil {
				ri.trial = t
				fillTrialMeta(tm, t)
				ri.Stats = replay.Stats(t.Rows())
				ri.trigOffer = trigOffered(t)
				if st, err := time.Parse(time.RFC3339Nano, t.StartedAt); err == nil {
					ri.started = st
				}
				if lt, err := time.Parse(time.RFC3339Nano, t.LoadT0); err == nil {
					ri.loadT0 = lt
				}
			}
		}
		if ri.trial == nil && s.agg != "" {
			if rows, err := replay.ReadAgg(s.agg); err == nil {
				ri.Stats = replay.Stats(rows)
			}
			if fi, err := os.Stat(s.agg); err == nil {
				ri.started = fi.ModTime().Add(-time.Duration(ri.Stats.Rows) * time.Second)
			}
		}
		if ri.loadT0.IsZero() {
			ri.loadT0 = ri.started
		}
		ri.path = s.agg
		if !ri.started.IsZero() {
			ri.StartedAt = ri.started.UTC().Format(time.RFC3339Nano)
			if !created.IsZero() {
				ri.StartS = ri.started.Sub(created).Seconds()
			}
		}
		ri.Trial = tm
		ri.Baseline = tm.Kind == "baseline"
		out = append(out, ri)
	}
	return out
}

func fillTrialMeta(tm *TrialMeta, t *replay.Trial) {
	tm.N, tm.Kind = t.N, t.Kind
	tm.HypothesisID, tm.Seed = t.HypothesisID, t.Seed
	tm.TriggerOn, tm.Surge, tm.LoadL, tm.TriggerS = t.TriggerOn, t.Surge, t.LoadL, t.TriggerS
	if len(t.Trigger) > 0 && string(t.Trigger) != "null" {
		tm.Trigger = t.Trigger
	}
	if len(t.Env) > 0 && string(t.Env) != "null" {
		tm.Env = t.Env
	}
	tm.Verdict, tm.Reason, tm.Metrics = t.Verdict.Class, t.Verdict.Reason, t.Verdict.Metrics
	tm.Signals, tm.OOMs = t.Signals, t.OOMs
	tm.Events = t.Events
	if tm.Events == nil {
		tm.Events = []replay.LeverEvent{}
	}
	tm.InfraInvalid = t.InfraOOM()
	tm.WallS, tm.Hysteresis, tm.EntryRestarts = t.WallS, t.Hysteresis, t.EntryRestarts
	if b, ok := t.Band(); ok {
		tm.Band = &b
	}
	tm.Replicas = len(t.LB)
	p := t.Protocol
	tm.Protocol = &p
	tm.Complete = true
}

// trialBundle builds the bundle for a trial run (document if finished,
// rows if still running).
func trialBundle(inv *Investigation, r *RunInfo, top replay.Topology) (*replay.Bundle, error) {
	opt := replay.BuildOptions{RunID: inv.ID + "/" + r.ID, SLOMS: targetSLO(inv.dir), BaselineRPS: inv.BaselineRPS}
	if r.trial != nil {
		return replay.BuildFromTrial(top, r.trial, opt), nil
	}
	rows, err := replay.ReadAgg(r.aggPath)
	if err != nil {
		return nil, err
	}
	return replay.BuildFromAgg(top, rows, opt), nil
}

// RunLedger is the run-level record: summary, model calls with tokens and
// wall time, and per-hypothesis outcomes.
type RunLedger struct {
	Method      string          `json:"method,omitempty"`
	Status      string          `json:"status,omitempty"`
	LLM         string          `json:"llm,omitempty"`
	Model       string          `json:"model,omitempty"`
	PostModel   string          `json:"post_model,omitempty"`
	WallS       float64         `json:"wall_s,omitempty"`
	RunBudget   int             `json:"run_budget,omitempty"`
	TestRuns    int             `json:"test_runs_used,omitempty"`
	TotalTrials int             `json:"total_trials,omitempty"`
	FirstConf   int             `json:"runs_to_first_confirmation,omitempty"`
	Thresholds  json.RawMessage `json:"thresholds,omitempty"`
	LLMTotals   json.RawMessage `json:"llm_totals,omitempty"`
	LLMCalls    json.RawMessage `json:"llm_calls,omitempty"`
	ModelCalls  json.RawMessage `json:"model_calls,omitempty"`
	Outcomes    json.RawMessage `json:"outcomes,omitempty"`
	Candidates  json.RawMessage `json:"candidates,omitempty"`
	FixRecord   json.RawMessage `json:"fix,omitempty"`
	Verify      json.RawMessage `json:"verify,omitempty"`
	Check       json.RawMessage `json:"check,omitempty"`
}

func nonNull(r json.RawMessage) json.RawMessage {
	if len(r) == 0 || string(r) == "null" {
		return nil
	}
	return r
}

func readLedger(dir string) *RunLedger {
	l := &RunLedger{}
	found := false
	if m, ok := readJSONFile(filepath.Join(dir, "summary.json")); ok {
		found = true
		l.Method, _ = m["method"].(string)
		l.Status, _ = m["status"].(string)
		l.LLM, _ = m["llm"].(string)
		l.Model, _ = m["model"].(string)
		l.PostModel, _ = m["post_model"].(string)
		l.WallS, _ = m["wall_s"].(float64)
		if v, ok := m["run_budget"].(float64); ok {
			l.RunBudget = int(v)
		}
		if v, ok := m["test_runs_used"].(float64); ok {
			l.TestRuns = int(v)
		}
		if v, ok := m["total_trials"].(float64); ok {
			l.TotalTrials = int(v)
		}
		if v, ok := m["runs_to_first_confirmation"].(float64); ok {
			l.FirstConf = int(v)
		}
		l.Thresholds, _ = json.Marshal(m["thresholds"])
		l.Thresholds = nonNull(l.Thresholds)
	}
	if m, ok := readJSONFile(filepath.Join(dir, "llm_calls.json")); ok {
		found = true
		l.LLMTotals, _ = json.Marshal(m["totals"])
		l.LLMCalls, _ = json.Marshal(m["calls"])
		l.LLMTotals, l.LLMCalls = nonNull(l.LLMTotals), nonNull(l.LLMCalls)
	} else if m, ok := readJSONFile(filepath.Join(dir, "suspect_record.json")); ok {
		// Before REPORT the ledger lives in the suspect record.
		found = true
		l.LLMTotals, _ = json.Marshal(m["llm_totals"])
		l.LLMCalls, _ = json.Marshal(m["llm_calls"])
		l.LLMTotals, l.LLMCalls = nonNull(l.LLMTotals), nonNull(l.LLMCalls)
	}
	for name, dst := range map[string]*json.RawMessage{
		"model_calls.json": &l.ModelCalls, "test_outcomes.json": &l.Outcomes, "hypotheses.json": &l.Candidates,
		"fix.json": &l.FixRecord, "verify.json": &l.Verify, "check.json": &l.Check,
	} {
		if r := nonNull(rawJSONFile(filepath.Join(dir, name))); r != nil {
			found = true
			*dst = r
		}
	}
	// Do not ship the patch text twice; the finding view carries it.
	if l.FixRecord != nil {
		var fr map[string]any
		if json.Unmarshal(l.FixRecord, &fr) == nil {
			delete(fr, "patch")
			l.FixRecord, _ = json.Marshal(fr)
		}
	}
	if !found {
		return nil
	}
	return l
}

// trialCaseBoard builds Case Board cards from the engine's candidates and
// per-hypothesis outcomes.
func trialCaseBoard(inv *Investigation) []caseCard {
	type cand struct {
		Hyp          map[string]any `json:"hypothesis"`
		Source       string         `json:"source"`
		PlannerAdded []string       `json:"planner_added"`
	}
	var cands []cand
	if raw := rawJSONFile(filepath.Join(inv.dir, "hypotheses.json")); raw != nil {
		_ = json.Unmarshal(raw, &cands)
	}
	type outcome struct {
		Candidate cand           `json:"candidate"`
		Effective map[string]any `json:"effective_hypothesis"`
		Status    string         `json:"status"`
		Reason    string         `json:"reason"`
		Own       struct {
			Trials []int `json:"trials"`
		} `json:"own_trigger"`
		Escalation *struct {
			Trials []int `json:"trials"`
		} `json:"escalation"`
		ControlTrials []int                 `json:"control_trials"`
		Signals       []replay.SignalResult `json:"signals"`
	}
	var outs []outcome
	if raw := rawJSONFile(filepath.Join(inv.dir, "test_outcomes.json")); raw != nil {
		_ = json.Unmarshal(raw, &outs)
	}
	byHyp := map[string]*outcome{}
	for i := range outs {
		if id, _ := outs[i].Candidate.Hyp["id"].(string); id != "" {
			byHyp[id] = &outs[i]
		}
	}
	// Candidates first in recorded order; outcomes for hypotheses not in
	// hypotheses.json (search methods) after.
	seen := map[string]bool{}
	var order []cand
	for _, c := range cands {
		id, _ := c.Hyp["id"].(string)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		order = append(order, c)
	}
	for _, o := range outs {
		id, _ := o.Candidate.Hyp["id"].(string)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		order = append(order, o.Candidate)
	}
	runByN := map[int]string{}
	runsByHyp := map[string][]string{}
	for _, r := range inv.Runs {
		if r.Trial == nil {
			continue
		}
		runByN[r.Trial.N] = r.ID
		if r.Trial.HypothesisID != "" {
			runsByHyp[r.Trial.HypothesisID] = append(runsByHyp[r.Trial.HypothesisID], r.ID)
		}
	}
	testing := false
	for _, p := range inv.Phases {
		if p.Name == "TEST" && p.Start != "" && p.End == "" {
			testing = true
		}
	}
	cards := []caseCard{}
	for _, c := range order {
		h := c.Hyp
		cc := caseCard{Runs: []string{}}
		cc.ID, _ = h["id"].(string)
		cc.Class, _ = h["class"].(string)
		cc.Author, _ = h["author"].(string)
		cc.Claim, _ = h["mechanism"].(string)
		cc.Predicted, _ = h["predicted_verdict"].(string)
		cc.Falsifier, _ = h["falsifier"].(string)
		cc.Source = c.Source
		cc.PlannerAdded = c.PlannerAdded
		if p, ok := h["prior"].(float64); ok {
			cc.Prior = &p
		}
		if sig, ok := h["signals"].([]any); ok {
			for _, s := range sig {
				if str, ok := s.(string); ok {
					cc.ClaimedSignals = append(cc.ClaimedSignals, str)
				}
			}
		}
		cc.Raw, _ = json.Marshal(h)
		if evs, ok := h["evidence"].([]any); ok {
			for _, e := range evs {
				em, _ := e.(map[string]any)
				ev := evidence{}
				ev.File, _ = em["file"].(string)
				if l, ok := em["line"].(float64); ok {
					ev.Line = int(l)
				}
				ev.Quote, _ = em["quote"].(string)
				ev.Excerpt = readExcerpt(inv.dir, ev.File, ev.Line, 4, ev.Quote)
				cc.Evidence = append(cc.Evidence, ev)
			}
		}
		cc.Runs = append(cc.Runs, runsByHyp[cc.ID]...)
		if o := byHyp[cc.ID]; o != nil {
			cc.Status = o.Status
			cc.Reason = o.Reason
			cc.Signals = o.Signals
			switch {
			case strings.HasPrefix(o.Status, "CONFIRMED"):
				cc.State = "confirmed"
			case o.Status == "REFUTED":
				cc.State = "refuted"
			default:
				cc.State = "not_confirmed"
			}
			for _, n := range o.ControlTrials {
				if id := runByN[n]; id != "" {
					cc.ControlRuns = append(cc.ControlRuns, id)
				}
			}
		} else if len(cc.Runs) > 0 && testing {
			cc.State = "testing"
		} else if inv.Done {
			cc.State = "not_tested"
		} else {
			cc.State = "suspected"
		}
		cards = append(cards, cc)
	}
	// Confirmed first, then testing, then the rest in recorded order.
	rank := map[string]int{"confirmed": 0, "testing": 1}
	sort.SliceStable(cards, func(i, j int) bool {
		ri, ok := rank[cards[i].State]
		if !ok {
			ri = 2
		}
		rj, ok := rank[cards[j].State]
		if !ok {
			rj = 2
		}
		return ri < rj
	})
	return cards
}

// edgeMapMeasured strips cells the engine did not measure: an UNMEASURED or
// ERROR cell is reported as null (drawn empty), never as a verdict.
func edgeMapMeasured(raw json.RawMessage, inv *Investigation) json.RawMessage {
	if raw == nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return raw
	}
	measured := 0
	if g, ok := m["grid"].([]any); ok {
		for _, row := range g {
			r, _ := row.([]any)
			for j, c := range r {
				s, _ := c.(string)
				if s == "" || s == "UNMEASURED" || s == "ERROR" {
					r[j] = nil
				} else {
					measured++
				}
			}
		}
	}
	// run_ids are "<inv>/trial/<n>"; the web app links cells by run id.
	runByN := map[int]string{}
	for _, r := range inv.Runs {
		if r.Trial != nil {
			runByN[r.Trial.N] = r.ID
		}
	}
	if ids, ok := m["run_ids"].([]any); ok {
		if _, has := m["runs"]; !has {
			out := make([][]any, len(ids))
			for i, row := range ids {
				r, _ := row.([]any)
				out[i] = make([]any, len(r))
				for j, c := range r {
					str, _ := c.(string)
					if k := strings.LastIndex(str, "/trial/"); k >= 0 {
						if n, err := strconv.Atoi(str[k+7:]); err == nil && runByN[n] != "" {
							out[i][j] = runByN[n]
						}
					}
				}
			}
			m["runs"] = out
		}
	}
	m["cells_measured_shown"] = measured
	out, _ := json.Marshal(m)
	return out
}

// trigOffered is the mean offered rps over the trial's trigger band (or the
// whole post-baseline stretch for a trial whose trigger was off).
func trigOffered(t *replay.Trial) float64 {
	a, b := t.Protocol.VulnerableEnd, t.Protocol.RecoveryEnd
	if band, ok := t.Band(); ok {
		a, b = band.On, band.Off
	}
	var sum float64
	n := 0
	for i, k := range t.Ticks {
		x := float64(i)
		if x >= a && x < b {
			sum += k.OfferedRPS
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

// liveTopology is the topology the investigation view draws: for trial
// engines, the per-replica layout rl-lb measured (from the first finished
// trial that recorded upstreams), so frames and nodes share ids.
func liveTopology(inv *Investigation, top replay.Topology) replay.Topology {
	for _, r := range inv.Runs {
		if r.trial != nil && len(r.trial.LB) > 0 {
			return replay.TopologyForTrial(top, r.trial)
		}
	}
	return top
}
