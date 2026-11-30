// resume.go makes `redline run` resumable (Section 10): the engine persists
// its in-memory state to runs/<inv>/engine_state.json after every step and
// every trial, and `redline run <target> --resume <inv>` reopens the
// investigation's state.db, reloads that state (trial timeseries come back
// from runs/<inv>/trials/*.json), takes the orchestrator lease once the
// killed holder's lease has expired, and continues from the last completed
// step. A step that was interrupted reruns; TEST skips candidates that were
// already decided, so finished trials are not repeated.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/orch"
	"github.com/Mohith26/redline/internal/store"
	"github.com/Mohith26/redline/internal/types"
)

type engineState struct {
	Method          string            `json:"method"`
	LLM             string            `json:"llm"`
	Profile         string            `json:"profile"`
	Seed            int64             `json:"seed"`
	Model           string            `json:"model"`
	RunBudget       int               `json:"run_budget"`
	TokenBudget     int               `json:"token_budget"`
	Replicas        int               `json:"replicas"`
	DetectOnly      bool              `json:"detect_only"`
	ExportScenarios string            `json:"export_scenarios,omitempty"`
	Worktree        string            `json:"worktree"`
	ComposeFile     string            `json:"compose_file"`
	ComposeOverride string            `json:"compose_override"`
	HostPorts       [2]int            `json:"host_ports"`
	ServiceMap      types.ServiceMap  `json:"service_map"`
	BaselineG0      float64           `json:"baseline_g0"`
	BaselineP0      float64           `json:"baseline_p0"`
	Candidates      []candidate       `json:"candidates"`
	ModelLog        []modelCall       `json:"model_log"`
	Outcomes        []hypOutcome      `json:"outcomes"`
	TrialSeq        int               `json:"trial_seq"`
	RunsUsed        int               `json:"runs_used"`
	TrialPaths      []string          `json:"trial_paths"`
	FirstConfirm    int               `json:"first_confirm_run"`
	Edges           []leverEdge       `json:"edges"`
	Tuple           map[string]any    `json:"tuple"`
	Safe            map[string]any    `json:"safe_neighbor"`
	EdgeMapPath     string            `json:"edge_map_path"`
	FixRec          fixRecord         `json:"fix"`
	FixApplied      bool              `json:"fix_applied"`
	VerifyRec       verifyRecord      `json:"verify"`
	LLMCalls        int               `json:"llm_calls"`
	LLMTokens       int               `json:"llm_tokens"`
	LLMErrors       int               `json:"llm_errors"`
	StartedAt       time.Time         `json:"started_at"`
	Resumes         int               `json:"resumes"`
	CodeAccess      string            `json:"code_access,omitempty"`
	Subnets         map[string]string `json:"subnets,omitempty"`
}

func (rc *runCtx) statePath() string { return filepath.Join(rc.runsDir, "engine_state.json") }

// saveState writes engine_state.json atomically (temp file + rename).
func (rc *runCtx) saveState() {
	st := engineState{
		Method: rc.method, LLM: rc.llmMode, Profile: rc.profile, Seed: rc.seed, Model: rc.model,
		RunBudget: rc.runBudget, TokenBudget: rc.tokenBudget, Replicas: rc.target.Replicas,
		DetectOnly: rc.detectOnly, ExportScenarios: rc.exportScenarios,
		Worktree: rc.worktree, ComposeFile: rc.composeFile, ComposeOverride: rc.composeOverride,
		HostPorts: rc.hostPorts, ServiceMap: rc.serviceMap,
		BaselineG0: rc.confirmBaselineGoodput, BaselineP0: rc.confirmBaselineP99MS,
		Candidates: rc.candidates, ModelLog: rc.modelLog, Outcomes: rc.outcomes,
		TrialSeq: rc.trialSeq, RunsUsed: rc.runsUsed, FirstConfirm: rc.firstConfirmRun,
		Edges: rc.edges, Tuple: rc.tuple, Safe: rc.safeNeighbor, EdgeMapPath: rc.edgeMapPath,
		FixRec: rc.fixRec, FixApplied: rc.fixApplied, VerifyRec: rc.verifyRec,
		LLMCalls: rc.llmCalls, LLMTokens: rc.llmTokens, LLMErrors: rc.llmErrors,
		StartedAt: rc.startedAt, Resumes: rc.resumes, CodeAccess: rc.codeAccess, Subnets: rc.subnets,
	}
	for _, t := range rc.trials {
		st.TrialPaths = append(st.TrialPaths, t.Path)
	}
	b, err := json.MarshalIndent(st, "", " ")
	if err != nil {
		return
	}
	tmp := rc.statePath() + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, rc.statePath())
	}
}

// loadState restores the engine state written by saveState.
func (rc *runCtx) loadState() error {
	b, err := os.ReadFile(rc.statePath())
	if err != nil {
		return err
	}
	var st engineState
	if err := json.Unmarshal(b, &st); err != nil {
		return err
	}
	rc.method, rc.llmMode, rc.profile, rc.seed, rc.model = st.Method, st.LLM, st.Profile, st.Seed, st.Model
	rc.runBudget, rc.tokenBudget, rc.detectOnly, rc.exportScenarios = st.RunBudget, st.TokenBudget, st.DetectOnly, st.ExportScenarios
	rc.codeAccess = st.CodeAccess
	rc.subnets = st.Subnets
	if rc.codeAccess != "" {
		setCodeAccess(rc.codeAccess)
	}
	if st.Replicas > 0 {
		rc.target.Replicas = st.Replicas
	}
	rc.worktree, rc.hostPorts, rc.serviceMap = st.Worktree, st.HostPorts, st.ServiceMap
	if st.ComposeFile != "" {
		rc.composeFile = st.ComposeFile
	}
	rc.composeOverride = st.ComposeOverride
	rc.confirmBaselineGoodput, rc.confirmBaselineP99MS = st.BaselineG0, st.BaselineP0
	rc.candidates, rc.modelLog, rc.outcomes = st.Candidates, st.ModelLog, st.Outcomes
	rc.trialSeq, rc.runsUsed, rc.firstConfirmRun = st.TrialSeq, st.RunsUsed, st.FirstConfirm
	rc.edges, rc.tuple, rc.safeNeighbor, rc.edgeMapPath = st.Edges, st.Tuple, st.Safe, st.EdgeMapPath
	rc.fixRec, rc.fixApplied, rc.verifyRec = st.FixRec, st.FixApplied, st.VerifyRec
	rc.llmCalls, rc.llmTokens, rc.llmErrors = st.LLMCalls, st.LLMTokens, st.LLMErrors
	rc.startedAt, rc.resumes = st.StartedAt, st.Resumes+1
	for _, p := range st.TrialPaths {
		tb, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var tf trialFile
		if err := json.Unmarshal(tb, &tf); err != nil {
			continue
		}
		tr := tf.trialResult
		tr.ts = &judge.Timeseries{Ticks: tf.Ticks}
		tr.proto = tf.Protocol
		tr.containers = tf.Containers
		for _, e := range tr.Events {
			if e.ID == "L9" && e.Action == "apply" && e.OK {
				tr.restarted = true
			}
		}
		rc.trials = append(rc.trials, tr)
	}
	rc.pickFinding()
	return nil
}

// openForResume builds a runCtx for an existing investigation directory.
func openForResume(targetRef, runsDir, invID string) (*runCtx, error) {
	absTarget, err := resolveTarget(targetRef)
	if err != nil {
		return nil, err
	}
	invRuns := filepath.Join(runsDir, invID)
	ty, err := loadTargetConfig(absTarget, invRuns)
	if err != nil {
		return nil, err
	}
	dbPath := filepath.Join(invRuns, "state.db")
	if _, err := os.Stat(dbPath); err != nil {
		return nil, fmt.Errorf("resume: %s not found", dbPath)
	}
	s, err := store.Open(dbPath)
	if err != nil {
		return nil, err
	}
	if _, err := s.GetInvestigation(context.Background(), invID); err != nil {
		s.Close()
		return nil, fmt.Errorf("resume: %w", err)
	}
	rc := &runCtx{
		targetDir: absTarget, targetName: ty.Name, invID: invID, runsDir: invRuns, dbPath: dbPath,
		store: s, target: ty, composeFile: filepath.Join(absTarget, "compose.yaml"), projectName: "rl-" + invID,
		cassettePath: filepath.Join("cassettes", ty.Name+".json"),
	}
	if err := rc.loadState(); err != nil {
		s.Close()
		return nil, fmt.Errorf("resume: engine state: %w", err)
	}
	return rc, nil
}

// withSave wraps every step so state is persisted after it completes.
func (rc *runCtx) withSave(steps map[orch.State]orch.StepFn) map[orch.State]orch.StepFn {
	out := map[orch.State]orch.StepFn{}
	for k, fn := range steps {
		fn := fn
		out[k] = func(ctx context.Context, inv string) error {
			err := fn(ctx, inv)
			rc.saveState()
			return err
		}
	}
	return out
}

// decided reports whether TEST already reached a decision for candidate id
// (used on resume so finished candidates are not rerun).
func (rc *runCtx) decided(id string) bool {
	for _, o := range rc.outcomes {
		if o.Candidate.Hyp.ID == id {
			return true
		}
	}
	return false
}
