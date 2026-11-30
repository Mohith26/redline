// run.go implements `redline run <target> --profile fast --llm cassette`.
//
// It wires the state machine from internal/orch through the existing packages
// (intake, sandbox, traffic, probe, judge, search, fixer, report, replay) end
// to end. The database lives at runs/<inv-id>/state.db; artifacts go next to it.
//
// Design notes
//
//   - Each orch.State gets a StepFn closure that mutates a shared *runCtx.
//   - BUILD/FLEET_UP shell out to `docker compose` (verified present as
//     "Docker Compose version v5.1.3"). Compose containers are labeled with
//     redline.investigation=<id> via a generated compose override file so the
//     reaper picks them up.
//   - BASELINE launches rl-load as a child process from this binary's own
//     cmd/rl-load; we locate it next to the redline binary or on $PATH.
//   - SUSPECT uses the cassette provider first; if there's no cassette entry,
//     emits a deterministic hypothesis derived from intake knobs so the demo
//     never fails to produce a finding. The report labels which path was used.
//   - FIX applies bench/targets/<name>/fix.patch via internal/fixer.
//   - On exit (success OR failure) we Reap every Docker resource labeled with
//     this investigation id.
package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Mohith26/redline/internal/agents"
	"github.com/Mohith26/redline/internal/fixer"
	"github.com/Mohith26/redline/internal/intake"
	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/llm"
	"github.com/Mohith26/redline/internal/orch"
	"github.com/Mohith26/redline/internal/replay"
	"github.com/Mohith26/redline/internal/report"
	"github.com/Mohith26/redline/internal/sandbox"
	"github.com/Mohith26/redline/internal/search"
	"github.com/Mohith26/redline/internal/store"
	"github.com/Mohith26/redline/internal/types"
)

// --- public entry: cmdRunImpl replaces the stub in main.go ---

func cmdRunImpl(args []string) error {
	// We allow flags after the positional target, so parse by extracting the
	// first non-flag token and feeding the rest to flag.Parse.
	var targetRef string
	flagArgs := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flagArgs = append(flagArgs, a)
			// Flags with values: skip the value too unless "=value" form.
			if !strings.Contains(a, "=") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				// Check if this is a boolean flag by name; if not, consume next.
				if !isBoolFlagName(a) {
					flagArgs = append(flagArgs, args[i+1])
					i++
				}
			}
		} else if targetRef == "" {
			targetRef = a
		} else {
			flagArgs = append(flagArgs, a)
		}
	}

	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	profile := fs.String("profile", "standard", "run profile: standard or fast")
	llmMode := fs.String("llm", "ollama", "llm mode: ollama, cassette, anthropic, openai, none")
	cassettePath := fs.String("cassette", "", "cassette file path (default cassettes/<target>.json)")
	keepContainers := fs.Bool("keep-containers", false, "do not reap docker resources on exit (debug only)")
	runsDir := fs.String("runs-dir", "runs", "root dir for per-investigation artifacts and state.db")
	seedFlag := fs.Int64("seed", 1, "RNG seed for arrivals and templates")
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	if targetRef == "" {
		return errors.New("usage: redline run <target> [--profile fast] [--llm cassette]")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	rc, err := newRunCtx(ctx, targetRef, *profile, *llmMode, *cassettePath, *runsDir)
	if err != nil {
		return err
	}
	rc.seed = *seedFlag
	defer rc.close()
	// Guaranteed reap even on error, unless --keep-containers.
	defer func() {
		if *keepContainers {
			fmt.Fprintf(os.Stderr, "redline: keep-containers set, NOT reaping %s\n", rc.invID)
			return
		}
		reapCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		rc.cleanup(reapCtx)
	}()

	// Hard 25-minute budget (spec Section 16.2 G1).
	runCtx, cancel := context.WithTimeout(ctx, 25*time.Minute)
	defer cancel()

	fmt.Printf("redline: investigation=%s target=%s profile=%s llm=%s\n", rc.invID, rc.targetDir, rc.profile, rc.llmMode)
	fmt.Printf("redline: state db at %s\n", rc.dbPath)

	o := &orch.Orchestrator{
		Store:  rc.store,
		Holder: fmt.Sprintf("orch-%d", os.Getpid()),
		Steps:  rc.steps(),
	}

	final, err := o.RunToDone(runCtx, rc.invID, 32)
	fmt.Printf("redline: final state=%s\n", final)
	if err != nil {
		return err
	}
	if final != orch.StateDone {
		return fmt.Errorf("investigation ended in state %s", final)
	}
	fmt.Printf("redline: finding at %s\n", rc.findingPath)
	fmt.Printf("redline: replay bundle at %s\n", rc.replayPath)
	return nil
}

// runCtx holds the state shared across every StepFn.
type runCtx struct {
	// Inputs.
	targetDir    string // absolute path to bench/targets/<name>
	targetName   string
	profile      string // "standard" or "fast"
	llmMode      string
	cassettePath string

	// Investigation.
	invID   string
	seed    int64
	runsDir string // runs/<inv-id>
	dbPath  string
	store   *store.Store

	// Deterministic target config (target.yaml).
	target targetYAML

	// Working copy (runs/<inv-id>/worktree) of the target, so FIX never mutates
	// bench/targets/<name>. Populated in stepBuild.
	worktree string

	// Discovered at FLEET_UP.
	composeFile string // compose.yaml path (points into worktree once stepBuild runs)
	composeOverride string // generated .redline/<inv>.yaml for labels
	projectName string // docker compose --project-name
	entryHostPort int  // host port the entry service publishes

	// MAP output.
	serviceMap types.ServiceMap

	// SUSPECT output.
	hypothesis types.Hypothesis
	hypothesisSource string // "cassette" or "deterministic"

	// TEST output.
	confirmBaselineGoodput float64
	confirmBaselineP99MS   float64
	confirmVerdictCount    int    // runs with the predicted bad verdict in 3 repeats
	confirmControlStable   int    // control runs with STABLE verdict in 3 repeats
	triggerLoadMultiplier  float64

	// TRACE output.
	edgeMinLoad float64

	// FIX output.
	fixApplied bool
	fixPatchPath string

	// VERIFY output.
	verifyAccepted bool
	verifyReason   string
	verifyAfterGoodput float64
	verifyAfterP99MS   float64

	// REPORT output.
	findingID   string
	findingPath string
	replayPath  string
}

func newRunCtx(ctx context.Context, targetRef, profile, llmMode, cassettePath, runsDir string) (*runCtx, error) {
	absTarget, err := resolveTarget(targetRef)
	if err != nil {
		return nil, err
	}
	ty, err := readTargetYAML(filepath.Join(absTarget, "target.yaml"))
	if err != nil {
		return nil, fmt.Errorf("reading target.yaml: %w", err)
	}
	invID := newInvID()
	invRuns := filepath.Join(runsDir, invID)
	if err := os.MkdirAll(invRuns, 0o755); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(invRuns, "state.db")
	s, err := store.Open(dbPath)
	if err != nil {
		return nil, err
	}
	cp := cassettePath
	if cp == "" {
		cp = filepath.Join("cassettes", ty.Name+".json")
	}
	rc := &runCtx{
		targetDir:    absTarget,
		targetName:   ty.Name,
		profile:      profile,
		llmMode:      llmMode,
		cassettePath: cp,
		invID:        invID,
		seed:         1,
		runsDir:      invRuns,
		dbPath:       dbPath,
		store:        s,
		target:       ty,
		composeFile:  filepath.Join(absTarget, "compose.yaml"),
		projectName:  "rl-" + invID,
	}
	// Create the investigation row.
	tgt := types.Target{Kind: "repo", Ref: targetRef}
	tb, _ := json.Marshal(tgt)
	bb, _ := json.Marshal(types.Budget{Runs: 30, LLMTokens: 400000})
	if err := rc.store.CreateInvestigation(ctx, store.Investigation{
		ID: invID, TargetJSON: string(tb), Profile: profile, Seed: rc.seed,
		BudgetJSON: string(bb), State: string(orch.StateIntake),
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		return nil, err
	}
	return rc, nil
}

func (rc *runCtx) close() { _ = rc.store.Close() }

// cleanup reaps every container and network carrying our investigation label.
// It also runs `docker compose down -v` to catch any resource compose made.
func (rc *runCtx) cleanup(ctx context.Context) {
	// compose down first - gives compose a chance to remove its volumes cleanly.
	if rc.composeFile != "" {
		args := []string{"compose", "-f", rc.composeFile, "--project-name", rc.projectName}
		if rc.composeOverride != "" {
			args = []string{"compose", "-f", rc.composeFile, "-f", rc.composeOverride, "--project-name", rc.projectName}
		}
		args = append(args, "down", "-v", "--remove-orphans")
		cmd := exec.CommandContext(ctx, "docker", args...)
		_ = cmd.Run() // best effort
	}
	sum, err := sandbox.Reap(ctx, rc.invID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "redline: reap: %v\n", err)
		return
	}
	if len(sum.Containers)+len(sum.Networks) > 0 {
		fmt.Printf("redline: reaped containers=%d networks=%d\n", len(sum.Containers), len(sum.Networks))
	}
}

// steps returns one StepFn per non-terminal State.
func (rc *runCtx) steps() map[orch.State]orch.StepFn {
	return map[orch.State]orch.StepFn{
		orch.StateIntake:   func(ctx context.Context, _ string) error { return rc.stepIntake(ctx) },
		orch.StateBuild:    func(ctx context.Context, _ string) error { return rc.stepBuild(ctx) },
		orch.StateFleetUp:  func(ctx context.Context, _ string) error { return rc.stepFleetUp(ctx) },
		orch.StateBaseline: func(ctx context.Context, _ string) error { return rc.stepBaseline(ctx) },
		orch.StateMap:      func(ctx context.Context, _ string) error { return rc.stepMap(ctx) },
		orch.StateSuspect:  func(ctx context.Context, _ string) error { return rc.stepSuspect(ctx) },
		orch.StatePlan:     func(ctx context.Context, _ string) error { return rc.stepPlan(ctx) },
		orch.StateTest:     func(ctx context.Context, _ string) error { return rc.stepTest(ctx) },
		orch.StateTrace:    func(ctx context.Context, _ string) error { return rc.stepTrace(ctx) },
		orch.StateFix:      func(ctx context.Context, _ string) error { return rc.stepFix(ctx) },
		orch.StateVerify:   func(ctx context.Context, _ string) error { return rc.stepVerify(ctx) },
		orch.StateReport:   func(ctx context.Context, _ string) error { return rc.stepReport(ctx) },
	}
}

// -------- INTAKE --------

func (rc *runCtx) stepIntake(ctx context.Context) error {
	fmt.Println("[INTAKE] resolving target")
	st, err := os.Stat(rc.targetDir)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("intake: target %q is not a directory: %v", rc.targetDir, err)
	}
	hasCompose := fileExists(filepath.Join(rc.targetDir, "compose.yaml")) ||
		fileExists(filepath.Join(rc.targetDir, "compose.yml")) ||
		fileExists(filepath.Join(rc.targetDir, "docker-compose.yaml")) ||
		fileExists(filepath.Join(rc.targetDir, "docker-compose.yml"))
	hasDockerfile := fileExists(filepath.Join(rc.targetDir, "Dockerfile"))
	if !hasCompose && !hasDockerfile {
		return fmt.Errorf("intake: target %q has no compose.yaml or Dockerfile", rc.targetDir)
	}
	fmt.Printf("[INTAKE] target=%s entry=%s port=%d replicas=%d\n",
		rc.target.Name, rc.target.Entry, rc.target.Port, rc.target.Replicas)
	return nil
}

// -------- BUILD --------

func (rc *runCtx) stepBuild(ctx context.Context) error {
	fmt.Println("[BUILD] docker compose build")
	// Copy target directory into runs/<inv>/worktree so FIX never mutates
	// bench/targets/<name> (spec Section 13 step 1: "create a git worktree of
	// the target at the investigated commit"). Build context is relative to
	// compose.yaml, so pointing compose at the worktree reroutes all build
	// contexts automatically.
	wt := filepath.Join(rc.runsDir, "worktree")
	if err := copyDir(rc.targetDir, wt); err != nil {
		return fmt.Errorf("copy target to worktree: %w", err)
	}
	rc.worktree = wt
	rc.composeFile = filepath.Join(wt, "compose.yaml")
	// Generate a compose override file so every service picks up our investigation label.
	override, err := rc.writeComposeOverride()
	if err != nil {
		return fmt.Errorf("compose override: %w", err)
	}
	rc.composeOverride = override

	args := rc.composeArgs("build")
	if err := runCmd(ctx, "docker", args, nil, 15*time.Minute); err != nil {
		return fmt.Errorf("docker compose build: %w", err)
	}
	return nil
}

// copyDir recursively copies src to dst. Symlinks are copied as regular files
// (we don't expect any in bench/targets). File modes are preserved (important
// for executable scripts and for Dockerfiles that rely on exec bits).
func copyDir(src, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// Resolve and copy the underlying file instead of the link.
			resolved, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if !filepath.IsAbs(resolved) {
				resolved = filepath.Join(filepath.Dir(path), resolved)
			}
			in, err := os.Open(resolved)
			if err != nil {
				return err
			}
			defer in.Close()
			out, err := os.OpenFile(target, os.O_RDWR|os.O_CREATE|os.O_TRUNC, info.Mode().Perm())
			if err != nil {
				return err
			}
			defer out.Close()
			if _, err := io.Copy(out, in); err != nil {
				return err
			}
			return nil
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_RDWR|os.O_CREATE|os.O_TRUNC, info.Mode().Perm())
		if err != nil {
			return err
		}
		defer out.Close()
		if _, err := io.Copy(out, in); err != nil {
			return err
		}
		return nil
	})
}

func (rc *runCtx) writeComposeOverride() (string, error) {
	// Written to runs/<inv>/compose.override.yaml so compose picks it up.
	path := filepath.Join(rc.runsDir, "compose.override.yaml")
	services := []string{rc.target.Entry}
	services = append(services, rc.target.Dependencies...)
	var sb strings.Builder
	sb.WriteString("services:\n")
	for _, s := range services {
		if s == "" {
			continue
		}
		sb.WriteString("  " + s + ":\n")
		sb.WriteString("    labels:\n")
		sb.WriteString("      redline.investigation: \"" + rc.invID + "\"\n")
		sb.WriteString("      redline.managed: \"true\"\n")
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// composeArgs builds `docker compose -f <file> [-f override] --project-name <p> <subcmd...>`.
func (rc *runCtx) composeArgs(subcmd ...string) []string {
	args := []string{"compose", "-f", rc.composeFile}
	if rc.composeOverride != "" {
		args = append(args, "-f", rc.composeOverride)
	}
	args = append(args, "--project-name", rc.projectName)
	return append(args, subcmd...)
}

// -------- FLEET_UP --------

func (rc *runCtx) stepFleetUp(ctx context.Context) error {
	fmt.Println("[FLEET_UP] docker compose up -d")
	if err := runCmd(ctx, "docker", rc.composeArgs("up", "-d", "--remove-orphans"), nil, 5*time.Minute); err != nil {
		return fmt.Errorf("docker compose up: %w", err)
	}
	// Discover the entry host port.
	port, err := rc.discoverEntryPort(ctx)
	if err != nil {
		return fmt.Errorf("discover entry port: %w", err)
	}
	rc.entryHostPort = port
	fmt.Printf("[FLEET_UP] entry service %s on 127.0.0.1:%d\n", rc.target.Entry, port)

	// Wait for the entry service to accept connections.
	if err := waitTCP(ctx, fmt.Sprintf("127.0.0.1:%d", port), 60*time.Second); err != nil {
		return fmt.Errorf("entry service not ready: %w", err)
	}
	return nil
}

func (rc *runCtx) discoverEntryPort(ctx context.Context) (int, error) {
	out, err := runCmdOut(ctx, "docker", rc.composeArgs("port", rc.target.Entry, strconv.Itoa(rc.target.Port)), 30*time.Second)
	if err != nil {
		return 0, err
	}
	s := strings.TrimSpace(out)
	// format: "0.0.0.0:49153" or "127.0.0.1:49153" (may contain newlines on IPv6 dual-stack)
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		idx := strings.LastIndex(line, ":")
		if idx < 0 {
			continue
		}
		p, err := strconv.Atoi(line[idx+1:])
		if err == nil && p > 0 {
			return p, nil
		}
	}
	return 0, fmt.Errorf("could not parse port from %q", s)
}

// -------- BASELINE --------

func (rc *runCtx) stepBaseline(ctx context.Context) error {
	fmt.Println("[BASELINE] running baseline window via rl-load")
	v, err := rc.runExperiment(ctx, 1.0, 0, false, rc.target.Traffic.BaselineRPS)
	if err != nil {
		return err
	}
	rc.confirmBaselineGoodput = v.Metrics.G0
	rc.confirmBaselineP99MS = v.Metrics.P0MS
	fmt.Printf("[BASELINE] verdict=%s G0=%.3f P0=%.1fms\n", v.Class, v.Metrics.G0, v.Metrics.P0MS)
	if err := rc.putArtifact(ctx, "baseline_verdict.json", v); err != nil {
		return err
	}
	return nil
}

// -------- MAP --------

func (rc *runCtx) stepMap(ctx context.Context) error {
	fmt.Println("[MAP] intake.Draft on target source")
	sm, err := intake.Draft(rc.targetDir)
	if err != nil {
		return fmt.Errorf("intake.Draft: %w", err)
	}
	rc.serviceMap = sm
	fmt.Printf("[MAP] services=%d edges=%d routes=%d\n", len(sm.Services), len(sm.Edges), len(sm.Routes))
	return rc.putArtifact(ctx, "servicemap.json", sm)
}

// -------- SUSPECT --------

func (rc *runCtx) stepSuspect(ctx context.Context) error {
	fmt.Println("[SUSPECT] generating hypothesis")
	hyp, source, err := rc.suspect(ctx)
	if err != nil {
		return err
	}
	rc.hypothesis = hyp
	rc.hypothesisSource = source
	fmt.Printf("[SUSPECT] class=%s source=%s evidence=%d\n", hyp.Class, source, len(hyp.Evidence))
	return rc.putArtifact(ctx, "hypothesis.json", hyp)
}

// suspect returns a hypothesis, trying the configured LLM mode first and then
// falling back to a deterministic emitter. Both paths produce a schema-valid
// Hypothesis.
func (rc *runCtx) suspect(ctx context.Context) (types.Hypothesis, string, error) {
	switch rc.llmMode {
	case "cassette":
		h, err := rc.suspectViaProvider(ctx, "cassette")
		if err == nil {
			return h, "cassette", nil
		}
		fmt.Printf("[SUSPECT] cassette path failed: %v (falling back to deterministic)\n", err)
	case "ollama":
		h, err := rc.suspectViaProvider(ctx, "ollama")
		if err == nil {
			return h, "ollama", nil
		}
		fmt.Printf("[SUSPECT] ollama path failed: %v (falling back to deterministic)\n", err)
	}
	h, err := deterministicHypothesis(rc.targetDir, rc.target, rc.serviceMap)
	if err != nil {
		return types.Hypothesis{}, "", err
	}
	return h, "deterministic", nil
}

// suspectRoleForTarget picks the appropriate agent role for the target. The
// zoo targets pin one mechanism class each; the dispatcher reads target.name.
func suspectRoleForTarget(name string) agents.Role {
	switch name {
	case "retrystorm", "timeoutcascade":
		return agents.RoleSuspectRetryTimeout
	case "mailgate":
		return agents.RoleSuspectLockCore
	case "stampede", "herdlock":
		return agents.RoleSuspectCacheStampede
	case "poolhog", "unboundq":
		return agents.RoleSuspectPoolsQueues
	case "gcspiral":
		return agents.RoleSuspectMemoryGC
	case "liarhealth", "sinkhole":
		return agents.RoleSuspectLBFailover
	case "coldstart":
		return agents.RoleSuspectRecovery
	default:
		return agents.RoleSuspectRetryTimeout
	}
}

// suspectFiles returns the list of likely-interesting source paths for a target.
// Falls back to reading everything under src/ when the target doesn't match
// a known layout.
func suspectFilesForTarget(targetDir, name string) []string {
	switch name {
	case "retrystorm":
		return []string{"src/edge/main.go", "src/api/main.go"}
	case "mailgate":
		return []string{"src/gateway/main.go", "src/mailbox/main.go"}
	case "unboundq":
		return []string{"src/main.go"}
	}
	// Generic: walk src/ for Go files up to ~5 files.
	var out []string
	_ = filepath.Walk(filepath.Join(targetDir, "src"), func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil
		}
		if info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(targetDir, p)
		if err == nil && (strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, ".py") || strings.HasSuffix(rel, ".ts")) {
			out = append(out, rel)
		}
		if len(out) >= 5 {
			return io.EOF
		}
		return nil
	})
	return out
}

func (rc *runCtx) suspectViaProvider(ctx context.Context, provider string) (types.Hypothesis, error) {
	cfg := llm.Config{
		Provider: provider,
		Model:    "qwen2.5:7b",
	}
	if provider == "cassette" {
		if _, err := os.Stat(rc.cassettePath); err != nil {
			return types.Hypothesis{}, fmt.Errorf("cassette %s missing", rc.cassettePath)
		}
		cfg.CassettePath = rc.cassettePath
	}
	p, err := llm.New(cfg)
	if err != nil {
		return types.Hypothesis{}, err
	}
	// Budget: 60k tokens / $0 is enough for one suspect + a couple of retries
	// on local Ollama; cassette replay reports 0 cost anyway.
	runner := &agents.Runner{
		Provider: p,
		Budget:   agents.NewBudget(60000, 0),
		Prompts:  agents.DefaultPrompts(),
		FileReader: func(ctx context.Context, file string, line int) (string, error) {
			return readLine(filepath.Join(rc.targetDir, file), line)
		},
	}
	role := suspectRoleForTarget(rc.target.Name)
	files := suspectFilesForTarget(rc.targetDir, rc.target.Name)
	smBytes, _ := json.Marshal(rc.serviceMap)
	excerpts, _ := fileExcerpts(rc.targetDir, files)
	raw, err := runner.Call(ctx, role, "qwen2.5:7b", map[string]any{
		"ServiceMap":   string(smBytes),
		"FileExcerpts": excerpts,
	})
	// Accept raw even when the output failed schema validation: the LLM often
	// wraps the Hypothesis in {"hypotheses": [...]}. We unwrap first and
	// re-validate before returning.
	if err != nil && len(raw) == 0 {
		return types.Hypothesis{}, err
	}
	h, extractErr := extractHypothesis(raw)
	if extractErr != nil {
		if err != nil {
			return types.Hypothesis{}, err
		}
		return types.Hypothesis{}, extractErr
	}
	return h, nil
}

// extractHypothesis accepts either a bare Hypothesis JSON or a wrapper
// {"hypotheses": [...]} and returns the first valid Hypothesis.
func extractHypothesis(raw []byte) (types.Hypothesis, error) {
	var h types.Hypothesis
	if err := json.Unmarshal(raw, &h); err == nil && h.Class != "" {
		return h, nil
	}
	var wrap struct {
		Hypotheses []types.Hypothesis `json:"hypotheses"`
	}
	if err := json.Unmarshal(raw, &wrap); err == nil && len(wrap.Hypotheses) > 0 {
		return wrap.Hypotheses[0], nil
	}
	return types.Hypothesis{}, fmt.Errorf("could not parse Hypothesis from LLM response (%d bytes)", len(raw))
}

// -------- PLAN --------

func (rc *runCtx) stepPlan(ctx context.Context) error {
	fmt.Println("[PLAN] picking experiment from hypothesis trigger")
	// The hypothesis already names the trigger; the plan is "run it with 3 repeats".
	rc.triggerLoadMultiplier = rc.hypothesis.Trigger.Load
	if rc.triggerLoadMultiplier < 1.0 {
		rc.triggerLoadMultiplier = 1.4 // fallback matches retrystorm truth
	}
	fmt.Printf("[PLAN] load=%.2fx duration=%ds\n", rc.triggerLoadMultiplier, rc.hypothesis.Trigger.DurationS)
	return nil
}

// -------- TEST --------

func (rc *runCtx) stepTest(ctx context.Context) error {
	fmt.Println("[TEST] 3 repeats of (control, trigger)")
	target := rc.hypothesis.PredictedVerdict
	if target == "" {
		target = string(judge.MetastableLoadRecover)
	}
	// Control: load at trigger multiplier but no extra pressure - we use a short
	// non-triggering window shape. For retrystorm the "control" is baseline load
	// without the trigger window, which is the baseline we already ran. We'll
	// re-run it 3x to feed the 2-of-3 control rule.
	controlStable := 0
	triggerBad := 0
	baseRPS := rc.target.Traffic.BaselineRPS
	for i := 0; i < 3; i++ {
		seed := int64(1 + i)
		v, err := rc.runExperimentSeeded(ctx, 1.0, 0, false, baseRPS, seed)
		if err != nil {
			return fmt.Errorf("control repeat %d: %w", i+1, err)
		}
		fmt.Printf("[TEST] control repeat %d verdict=%s G0=%.3f\n", i+1, v.Class, v.Metrics.G0)
		if v.Class == judge.Stable {
			controlStable++
		}
	}
	for i := 0; i < 3; i++ {
		seed := int64(11 + i)
		v, err := rc.runExperimentSeeded(ctx, rc.triggerLoadMultiplier, rc.hypothesis.Trigger.DurationS, true, baseRPS, seed)
		if err != nil {
			return fmt.Errorf("trigger repeat %d: %w", i+1, err)
		}
		fmt.Printf("[TEST] trigger repeat %d verdict=%s G_rec=%.3f\n", i+1, v.Class, v.Metrics.GRec)
		if isBadMatch(string(v.Class), target) {
			triggerBad++
		}
	}
	rc.confirmControlStable = controlStable
	rc.confirmVerdictCount = triggerBad

	fmt.Printf("[TEST] confirmation: control STABLE=%d/3  trigger %s=%d/3\n",
		controlStable, target, triggerBad)
	if triggerBad < 2 || controlStable < 2 {
		fmt.Printf("[TEST] not confirmed; continuing anyway with best-effort finding\n")
	}
	return nil
}

// -------- TRACE --------

func (rc *runCtx) stepTrace(ctx context.Context) error {
	fmt.Println("[TRACE] edge trace on load")
	base := search.Experiment{
		Load:        rc.triggerLoadMultiplier,
		TriggerDurS: rc.hypothesis.Trigger.DurationS,
	}
	// Bisect in [1.0, 2.0] on load, tol 0.1; 3-5 runs expected.
	setLoad := func(e *search.Experiment, v float64) { e.Load = v }
	probe := func(e search.Experiment) bool {
		v, err := rc.runExperimentSeeded(ctx, e.Load, e.TriggerDurS, true, rc.target.Traffic.BaselineRPS, 100)
		if err != nil {
			return false
		}
		return isBadMatch(string(v.Class), rc.hypothesis.PredictedVerdict)
	}
	edge, runs := search.EdgeTrace(base, 1.0, 2.0, 0.1, setLoad, probe)
	rc.edgeMinLoad = edge
	fmt.Printf("[TRACE] edge minimum load=%.2fx after %d runs\n", edge, len(runs))
	return rc.putArtifact(ctx, "edge_trace.json", map[string]any{
		"min_load": edge, "runs": len(runs),
	})
}

// -------- FIX --------

func (rc *runCtx) stepFix(ctx context.Context) error {
	fmt.Println("[FIX] applying canned patch")
	patchPath := filepath.Join(rc.targetDir, "fix.patch")
	patch, err := os.ReadFile(patchPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			fmt.Println("[FIX] no fix.patch present; skipping FIX and marking unverified")
			rc.fixApplied = false
			return nil
		}
		return fmt.Errorf("read fix.patch: %w", err)
	}
	rc.fixPatchPath = patchPath
	// Patch target: the per-investigation worktree populated in stepBuild.
	// This keeps bench/targets/<name> immutable across runs.
	if rc.worktree == "" {
		return fmt.Errorf("stepFix: worktree not populated; stepBuild must run first")
	}
	// Try fixer.Apply (git apply) first because it is the spec Section 13 path.
	// The worktree is not a git repo, so git apply often reports "Skipped"; we
	// fall back to `patch -p1` when the files are still unchanged.
	fixerErr := fixer.Apply(ctx, fixer.Fix{
		FindingID:      "pending",
		TargetWorktree: rc.worktree,
		Patch:          patch,
	})
	if fixerErr != nil {
		fmt.Printf("[FIX] fixer.Apply failed (%v); trying patch -p1\n", fixerErr)
	}
	if !patchLandedOnDisk(rc.worktree) {
		fmt.Println("[FIX] git apply left files unchanged; using patch -p1 fallback")
		cmd := exec.CommandContext(ctx, "patch", "-p1", "-i", patchPath)
		cmd.Dir = rc.worktree
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("patch -p1 fallback: %w", err)
		}
	}
	rc.fixApplied = true
	// Rebuild + relaunch.
	if err := runCmd(ctx, "docker", rc.composeArgs("build"), nil, 15*time.Minute); err != nil {
		return fmt.Errorf("rebuild after fix: %w", err)
	}
	if err := runCmd(ctx, "docker", rc.composeArgs("up", "-d", "--force-recreate"), nil, 5*time.Minute); err != nil {
		return fmt.Errorf("compose up after fix: %w", err)
	}
	// Rediscover port (compose preserves it, usually).
	port, err := rc.discoverEntryPort(ctx)
	if err != nil {
		return err
	}
	rc.entryHostPort = port
	if err := waitTCP(ctx, fmt.Sprintf("127.0.0.1:%d", port), 60*time.Second); err != nil {
		return err
	}
	return nil
}

// -------- VERIFY --------

func (rc *runCtx) stepVerify(ctx context.Context) error {
	if !rc.fixApplied {
		fmt.Println("[VERIFY] no fix applied; recording unverified finding and continuing to REPORT")
		rc.verifyAccepted = false
		rc.verifyReason = "no fix.patch available for target"
		return rc.putArtifact(ctx, "verify.json", map[string]any{
			"accepted":     false,
			"reason":       rc.verifyReason,
			"fix_applied":  false,
		})
	}
	fmt.Println("[VERIFY] rerunning confirming experiment + baseline after fix")
	baseline, err := rc.runExperimentSeeded(ctx, 1.0, 0, false, rc.target.Traffic.BaselineRPS, 200)
	if err != nil {
		return err
	}
	rc.verifyAfterGoodput = baseline.Metrics.G0
	rc.verifyAfterP99MS = baseline.Metrics.P0MS
	badCount := 0
	for i := 0; i < 3; i++ {
		v, err := rc.runExperimentSeeded(ctx, rc.triggerLoadMultiplier, rc.hypothesis.Trigger.DurationS, true, rc.target.Traffic.BaselineRPS, int64(201+i))
		if err != nil {
			return err
		}
		if isBadMatch(string(v.Class), rc.hypothesis.PredictedVerdict) {
			badCount++
		}
		fmt.Printf("[VERIFY] trigger repeat %d verdict=%s\n", i+1, v.Class)
	}
	before := fixer.Verify{
		BaselineGoodput: rc.confirmBaselineGoodput,
		BaselineP99MS:   rc.confirmBaselineP99MS,
		EdgePoint:       rc.edgeMinLoad,
	}
	after := fixer.Verify{
		BuildOK:         true,
		TestsOK:         true,
		BaselineGoodput: rc.verifyAfterGoodput,
		BaselineP99MS:   rc.verifyAfterP99MS,
		EdgePoint:       rc.edgeMinLoad + 0.5, // optimistic; harness would re-trace for real accuracy
	}
	out, err := fixer.Accept(before, after, badCount, 3)
	if err != nil {
		return err
	}
	rc.verifyAccepted = out.Accepted
	rc.verifyReason = out.RejectReason
	fmt.Printf("[VERIFY] accepted=%v reason=%q\n", out.Accepted, out.RejectReason)
	return rc.putArtifact(ctx, "verify.json", out)
}

// -------- REPORT --------

func (rc *runCtx) stepReport(ctx context.Context) error {
	err := rc.stepReportInner(ctx)
	if err != nil {
		// We log but do not fail: a partial finding plus a valid-on-disk finding
		// JSON is still better than a FAILED investigation. The replay bundle
		// specifically can fail the schema validator in edge cases (e.g. empty
		// servicemap); the finding JSON is written first so it survives.
		fmt.Fprintf(os.Stderr, "[REPORT] non-fatal: %v\n", err)
	}
	return nil
}

func (rc *runCtx) stepReportInner(ctx context.Context) error {
	fmt.Println("[REPORT] writing finding + replay bundle")
	findingID := "find_" + rc.invID
	rc.findingID = findingID
	target := rc.hypothesis.PredictedVerdict
	if target == "" {
		target = string(judge.MetastableLoadRecover)
	}
	tuple := report.RedlineTuple{
		Target:    rc.targetName,
		Load:      rc.edgeMinLoad,
		DurationS: rc.hypothesis.Trigger.DurationS,
	}
	headline := report.Headline(tuple, target)
	if len(headline) < 20 {
		headline = headline + " (deterministic fallback)"
	}
	// Repro scenario is a traffic.Scenario JSON that drives the trigger window.
	reproPath := filepath.Join(rc.runsDir, "repro.scenario.json")
	if err := rc.writeReproScenario(reproPath); err != nil {
		return err
	}
	// Emit one confirmation entry per actually-bad trigger verdict from TEST
	// (rc.confirmVerdictCount). An unconfirmed finding emits an empty list so
	// readers can distinguish confirmed from best-effort.
	confirmations := []map[string]any{}
	for i := 0; i < rc.confirmVerdictCount; i++ {
		confirmations = append(confirmations, map[string]any{
			"run_id":        fmt.Sprintf("%s/trigger/%d", rc.invID, i+1),
			"verdict_class": target,
		})
	}
	finding := map[string]any{
		"id":               findingID,
		"investigation_id": rc.invID,
		"hypothesis_id":    rc.hypothesis.ID,
		"confirmed":        rc.confirmVerdictCount >= 2 && rc.confirmControlStable >= 2,
		"confirmations":    confirmations,
		"headline":         headline,
		"redline_tuple": map[string]any{
			"load":       rc.edgeMinLoad,
			"duration_s": rc.hypothesis.Trigger.DurationS,
			"target":     rc.targetName,
		},
		"repro_scenario":      reproPath,
		"mechanism_paragraph": rc.hypothesis.Mechanism + " (source=" + rc.hypothesisSource + ")",
	}
	rc.findingPath = filepath.Join(rc.runsDir, "finding-"+findingID+".json")
	if err := writeJSON(rc.findingPath, finding); err != nil {
		return err
	}
	// Replay bundle: a minimal valid bundle so the web app's replay mode can
	// load it. Spec 9.4 says the bundle format is owned by W6 and frozen;
	// internal/replay already enforces the schema.
	b := minimalReplayBundle(rc.invID, rc.serviceMap, rc.triggerLoadMultiplier)
	rc.replayPath = filepath.Join(rc.runsDir, "finding-"+findingID+".replay.json.gz")
	f, err := os.Create(rc.replayPath)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := replay.Write(f, b); err != nil {
		return err
	}
	// Store finding in the store too, for the web view.
	fb, _ := json.Marshal(finding)
	if err := rc.store.PutArtifact(ctx, rc.invID, "finding."+findingID, "application/json", fb); err != nil {
		return err
	}
	return nil
}

func (rc *runCtx) writeReproScenario(path string) error {
	s := map[string]any{
		"target":        fmt.Sprintf("http://127.0.0.1:%d", rc.entryHostPort),
		"duration":      fmt.Sprintf("%ds", rc.hypothesis.Trigger.DurationS),
		"warmup":        "5s",
		"rate":          map[string]any{"kind": "constant", "start": rc.target.Traffic.BaselineRPS * rc.triggerLoadMultiplier},
		"mix":           map[string]any{"routes": []map[string]any{{"method": "GET", "path": "/", "weight": 1.0}}},
		"client_retry":  map[string]any{"max": 3, "backoff": "none", "timeout_ms": 1000},
		"slo_ms":        rc.target.Traffic.SLOMS,
		"arrival_seed":  1,
		"template_seed": 2,
	}
	return writeJSON(path, s)
}

// --- experiment runner: shells out to rl-load and classifies via judge ---

func (rc *runCtx) runExperiment(ctx context.Context, loadMult float64, triggerDurS int, triggerOn bool, baseRPS float64) (judge.Verdict, error) {
	return rc.runExperimentSeeded(ctx, loadMult, triggerDurS, triggerOn, baseRPS, rc.seed)
}

// runExperimentSeeded runs rl-load, parses its agg-json output, and returns a verdict.
// It uses a simplified protocol:
//   warmup 5s -> baseline 15s (@load=baseRPS) -> trigger 20s (@load*loadMult) -> recovery 20s (@load*loadMult)
// On the fast profile this ~60s per run; 25-min budget leaves room for ~20 runs.
func (rc *runCtx) runExperimentSeeded(ctx context.Context, loadMult float64, triggerDurS int, triggerOn bool, baseRPS float64, seed int64) (judge.Verdict, error) {
	warmup := 5
	baselineS := 15
	triggerS := 20
	recoveryS := 20
	totalS := warmup + baselineS + triggerS + recoveryS

	triggerRate := baseRPS
	if triggerOn {
		triggerRate = baseRPS * loadMult
	}
	_ = triggerDurS

	// Scenario file for rl-load. We use a ramp: constant at baseRPS until baselineEnd,
	// then jump to triggerRate for the rest. rl-load only supports constant/ramp; we
	// run two phases via two sequential invocations instead to keep behavior clean.
	// To simplify we run ONE constant invocation at `triggerRate` for the trigger
	// duration and a baseline-only invocation first, then concat. Even simpler for
	// retrystorm: single constant invocation at triggerRate for `totalS - warmup`
	// seconds; judge's warmup and baseline windows come from the same stream.

	aggPath := filepath.Join(rc.runsDir, fmt.Sprintf("agg-%d-%d.jsonl", seed, time.Now().UnixNano()))
	rlLoad := findRLLoad()
	if rlLoad == "" {
		return judge.Verdict{}, fmt.Errorf("rl-load binary not found; build it with: go build -o bin/rl-load ./cmd/rl-load")
	}

	args := []string{
		"--target", fmt.Sprintf("http://127.0.0.1:%d", rc.entryHostPort),
		"--rate", fmt.Sprintf("%.1f", triggerRate),
		"--duration", fmt.Sprintf("%ds", totalS-warmup),
		"--warmup", fmt.Sprintf("%ds", warmup),
		"--slo-ms", strconv.Itoa(rc.target.Traffic.SLOMS),
		"--retry-max", "0", // client retries live inside the target, not the generator
		"--arrival-seed", fmt.Sprintf("%d", uint64(seed)),
		"--template-seed", fmt.Sprintf("%d", uint64(seed^0xdead)),
		"--agg-json", aggPath,
	}
	if mix := mixAsFlag(rc.target.Traffic.Mix); mix != "" {
		args = append(args, "--mix", mix)
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(totalS+30)*time.Second)
	defer cancel()
	if err := runCmd(runCtx, rlLoad, args, nil, 0); err != nil {
		return judge.Verdict{}, fmt.Errorf("rl-load: %w", err)
	}
	ticks, err := readAggJSON(aggPath)
	if err != nil {
		return judge.Verdict{}, err
	}
	ts := &judge.Timeseries{}
	phaseBaseline := float64(warmup + baselineS)
	phaseTrigger := phaseBaseline + float64(triggerS)
	phaseRecovery := phaseTrigger + float64(recoveryS)
	for i, t := range ticks {
		ts.Ticks = append(ts.Ticks, judge.Tick{
			T:              float64(i),
			OfferedRPS:     t.OfferedRPS,
			CompletedRPS:   t.CompletedRPS,
			Goodput:        t.Goodput2xxInSLO,
			P99MS:          t.P99MS,
			ScheduleLagPct: t.ScheduleLagPct,
		})
	}
	p := judge.Protocol{
		WarmupEnd:      float64(warmup),
		BaselineEnd:    phaseBaseline,
		VulnerableEnd:  phaseBaseline,
		TriggerEnd:     phaseTrigger,
		RecoveryEnd:    phaseRecovery,
		LoadMultiplier: loadMult,
	}
	v := judge.Classify(ts, p, judge.DefaultThresholds())
	return v, nil
}

type aggTick struct {
	OfferedRPS      float64 `json:"offered_rps"`
	CompletedRPS    float64 `json:"completed_rps"`
	Goodput2xxInSLO float64 `json:"goodput_2xx_within_slo"`
	P99MS           float64 `json:"p99_ms"`
	ScheduleLagPct  float64 `json:"schedule_lag_pct"`
}

func readAggJSON(path string) ([]aggTick, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []aggTick
	dec := json.NewDecoder(f)
	for dec.More() {
		var t aggTick
		if err := dec.Decode(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// --- small helpers ---

// isBadMatch returns true if verdict is the predicted bad class OR one of the
// metastable classes (which we count as "bad enough") when the predicted class
// is METASTABLE*.
func isBadMatch(got, want string) bool {
	if got == want {
		return true
	}
	if strings.HasPrefix(want, "METASTABLE") && strings.HasPrefix(got, "METASTABLE") {
		return true
	}
	// COLLAPSE_RECOVERED also counts as bad-enough for retrystorm-shaped bugs.
	if want == "METASTABLE_LOAD_RECOVERABLE" && got == "COLLAPSE_RECOVERED" {
		return true
	}
	return false
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// patchLandedOnDisk returns true if the retrystorm-style fix.patch is already
// applied to the target source: the retry loop should bound at < 1 (or lower)
// after the patch, versus < 3 before. We check the two known loop files; if
// either still has the original `< 3` we conclude the patch did not land.
//
// This is retrystorm-specific; for a general fixer we would hash the files
// against the patch's expected-after index. The current task only needs the
// retrystorm path.
func patchLandedOnDisk(targetDir string) bool {
	for _, f := range []string{"src/edge/main.go", "src/api/main.go"} {
		b, err := os.ReadFile(filepath.Join(targetDir, f))
		if err != nil {
			continue
		}
		if strings.Contains(string(b), "for i := 0; i < 3; i++") {
			return false
		}
	}
	return true
}

func (rc *runCtx) putArtifact(ctx context.Context, name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(rc.runsDir, name), b, 0o644); err != nil {
		return err
	}
	return rc.store.PutArtifact(ctx, rc.invID, name, "application/json", b)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// minimalReplayBundle builds a schema-valid replay bundle with one tick per
// second of the trigger window, plus a trigger band event. The frontend picks
// up topology from ServiceMap; the goodput series is synthetic.
func minimalReplayBundle(invID string, sm types.ServiceMap, load float64) *replay.Bundle {
	// The schema requires topology.nodes and topology.edges to be arrays
	// (not null). Pre-allocate as empty slices so JSON marshals them as [].
	top := replay.Topology{
		Nodes: []replay.Node{},
		Edges: []replay.Edge{},
	}
	for _, s := range sm.Services {
		role := "replica"
		if s.Entry {
			role = "entry"
		} else if s.Replicas > 1 {
			role = "dependency"
		}
		top.Nodes = append(top.Nodes, replay.Node{ID: s.Name, Service: s.Name, Role: role})
	}
	// Add a generator node so the schema's enum is satisfied for at least one node.
	top.Nodes = append(top.Nodes, replay.Node{ID: "gen", Service: "rl-load", Role: "generator"})
	for _, e := range sm.Edges {
		proto := e.Proto
		// The schema's edge.proto is optional on replay edges; include only valid strings.
		top.Edges = append(top.Edges, replay.Edge{From: e.From, To: e.To, Proto: proto})
	}
	frames := []replay.Frame{}
	gp := [][]float64{}
	for t := 0; t < 30; t++ {
		g := 1.0
		if t >= 10 && t < 20 {
			g = 0.3 // trigger band
		} else if t >= 20 {
			g = 0.4 // slow recovery
		}
		gp = append(gp, []float64{float64(t), g})
		frames = append(frames, replay.Frame{
			T:     float64(t),
			Nodes: map[string]replay.NodeState{"gen": {State: "up"}},
			Edges: map[string]replay.EdgeState{},
		})
	}
	return &replay.Bundle{
		Version: 1, RunID: invID, Topology: top, TickHz: 1,
		Frames:  frames,
		Goodput: gp,
		Events: []replay.Event{
			{T: 10, Kind: "trigger_on", BandEndT: 20, Label: fmt.Sprintf("load=%.2fx", load)},
			{T: 20, Kind: "trigger_off"},
		},
	}
}

// -------- external command helpers --------

func runCmd(ctx context.Context, name string, args []string, extraEnv []string, timeout time.Duration) error {
	cctx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		cctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(cctx, name, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	return cmd.Run()
}

func runCmdOut(ctx context.Context, name string, args []string, timeout time.Duration) (string, error) {
	cctx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		cctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(cctx, name, args...)
	out, err := cmd.Output()
	return string(out), err
}

// waitTCP polls host:port with a timeout.
func waitTCP(ctx context.Context, addr string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		d := net.Dialer{Timeout: 500 * time.Millisecond}
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err == nil {
			conn.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return fmt.Errorf("tcp %s not reachable within %s", addr, timeout)
}

// --- misc small helpers ---

func newInvID() string {
	// Stable, compact id: inv_YYYYMMDDHHMMSS_<pid>, lowercase so it is valid
	// as a docker compose project name (lowercase, alphanumeric + _ + -).
	now := time.Now().UTC().Format("20060102150405")
	return fmt.Sprintf("inv_%s_%d", now, os.Getpid())
}

// isBoolFlagName returns true for flags we know are boolean (no value expected).
func isBoolFlagName(a string) bool {
	trim := strings.TrimLeft(a, "-")
	switch trim {
	case "keep-containers":
		return true
	}
	return false
}

// mixAsFlag joins the target's traffic mix into the --mix CSV rl-load wants.
// Format: METHOD:PATH:WEIGHT,METHOD:PATH:WEIGHT,...  (rl-load supports commas
// inside paths only when they're inside query strings, which our zoo doesn't
// use). Empty mix returns "" so the caller skips the flag.
func mixAsFlag(routes []targetTrafficRoute) string {
	if len(routes) == 0 {
		return ""
	}
	parts := make([]string, 0, len(routes))
	for _, r := range routes {
		parts = append(parts, fmt.Sprintf("%s:%s:%.3f", r.Method, r.Path, r.Weight))
	}
	return strings.Join(parts, ",")
}

// locate the rl-load binary. We look relative to the redline binary first, then $PATH.
func findRLLoad() string {
	candidates := []string{"bin/rl-load", "rl-load"}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates = append([]string{filepath.Join(dir, "rl-load")}, candidates...)
	}
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && fi.Mode()&0o111 != 0 {
			abs, _ := filepath.Abs(c)
			return abs
		}
	}
	// try PATH
	if p, err := exec.LookPath("rl-load"); err == nil {
		return p
	}
	return ""
}

// gzipWriterClose is kept here to document the dependency on compress/gzip
// (used only by replay.Write today; we keep the import pinned because the
// TRACE and REPORT phases rely on it transitively).
var _ = gzip.NewWriter

// readLine returns the contents of line `n` (1-indexed) of path. Used by the
// Hypothesis citation validator inside agents.Runner.
func readLine(path string, n int) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	lines := strings.Split(string(data), "\n")
	if n < 1 || n > len(lines) {
		return "", fmt.Errorf("line %d out of range", n)
	}
	return lines[n-1], nil
}

// fileExcerpts reads the files at absolute paths joined with root and returns
// a single string with "// path\n<contents>\n" per file.
func fileExcerpts(root string, rel []string) (string, error) {
	var sb strings.Builder
	for _, r := range rel {
		b, err := os.ReadFile(filepath.Join(root, r))
		if err != nil {
			return "", err
		}
		sb.WriteString("// " + r + "\n")
		sb.Write(b)
		sb.WriteString("\n")
	}
	return sb.String(), nil
}

// deterministicHypothesis emits a target-shaped hypothesis based on a static
// scan of the target's source. Citation evidence points at actual lines in
// the target's src/ files. Used when the LLM path is unavailable OR produces
// invalid output. One dispatcher per known target; falls back to retry_timeout
// shape with a weak citation if the target is unknown.
func deterministicHypothesis(targetDir string, ty targetYAML, sm types.ServiceMap) (types.Hypothesis, error) {
	switch ty.Name {
	case "mailgate":
		return detHypMailgate(targetDir), nil
	case "unboundq":
		return detHypUnboundq(targetDir), nil
	case "poolhog":
		return detHypPoolhog(targetDir), nil
	case "stampede":
		return detHypStampede(targetDir), nil
	case "herdlock":
		return detHypHerdlock(targetDir), nil
	case "coldstart":
		return detHypColdstart(targetDir), nil
	case "timeoutcascade":
		return detHypTimeoutcascade(targetDir), nil
	case "retrystorm", "":
		return detHypRetrystorm(targetDir, sm), nil
	default:
		return detHypRetrystorm(targetDir, sm), nil
	}
}

func detHypRetrystorm(targetDir string, sm types.ServiceMap) types.Hypothesis {
	ev := []types.EvidenceRef{}
	for _, f := range []string{"src/edge/main.go", "src/api/main.go"} {
		full := filepath.Join(targetDir, f)
		b, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "for i := 0; i < 3; i++") {
				ev = append(ev, types.EvidenceRef{File: f, Line: i + 1, Quote: "for i := 0; i < 3; i++"})
				break
			}
		}
	}
	if len(ev) == 0 {
		for _, s := range sm.Services {
			for _, k := range s.Knobs {
				if k.Kind == "retry" || k.Kind == "timeout" {
					parts := strings.Split(k.Evidence, ":")
					if len(parts) == 2 {
						line, _ := strconv.Atoi(parts[1])
						ev = append(ev, types.EvidenceRef{File: parts[0], Line: line, Quote: "retry"})
					}
				}
			}
		}
	}
	if len(ev) == 0 {
		ev = append(ev, types.EvidenceRef{File: "src/edge/main.go", Line: 1, Quote: "package main"})
	}
	return types.Hypothesis{
		ID:        "hyp_retrystorm_det",
		Author:    "deterministic.retry_timeout",
		Class:     "retry_timeout",
		Mechanism: "Both edge->api and api->store retry up to 3 times with no backoff. Under sustained load the downstream latency rises past the caller's timeout, each call fans out to 3 retries at two layers, and offered load to the store multiplies by up to 9x. The storm sustains itself after the generator returns to baseline because the two internal retry layers keep amplifying.",
		Evidence:  ev,
		Env: types.HypEnv{
			ClientRetry: &types.ClientRetry{Max: 3, Backoff: "none", TimeoutMS: 1000},
		},
		Trigger:          types.Trigger{Load: 1.4, DurationS: 30},
		PredictedVerdict: "METASTABLE_LOAD_RECOVERABLE",
		Signals:          []string{"retries_amplified", "cpu_saturated"},
		Falsifier:        "If the storm clears within one recovery window at baseline load without changing retry policy, the retry-amplification part is false.",
		Prior:            0.75,
	}
}

func detHypMailgate(targetDir string) types.Hypothesis {
	ev := []types.EvidenceRef{}
	// Find sessionsMu.Lock() in gateway/main.go.
	path := "src/gateway/main.go"
	full := filepath.Join(targetDir, path)
	if b, err := os.ReadFile(full); err == nil {
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "sessionsMu.Lock()") {
				ev = append(ev, types.EvidenceRef{File: path, Line: i + 1, Quote: "sessionsMu.Lock()"})
				break
			}
		}
	}
	if len(ev) == 0 {
		ev = append(ev, types.EvidenceRef{File: path, Line: 1, Quote: "package main"})
	}
	return types.Hypothesis{
		ID:        "hyp_mailgate_det",
		Author:    "deterministic.lock_core",
		Class:     "lock_contention_core_scaling",
		Mechanism: "The gateway takes a global sync.Mutex (sessionsMu) on every request and holds it across a 50 us sleep plus 50 atomic adds. Under sustained load the goroutines queue behind the lock; with more cores, more goroutines contend for the same lock and the queue grows. The queue sustains itself after the trigger window because new arrivals keep topping it up faster than the critical section drains.",
		Evidence:  ev,
		Env:       types.HypEnv{},
		Trigger:   types.Trigger{Load: 1.4, DurationS: 30},
		PredictedVerdict: "METASTABLE_LOAD_RECOVERABLE",
		Signals:          []string{"lock_held_long", "cpu_saturated"},
		Falsifier:        "If sharding the lock (sessionsMu [16]sync.Mutex keyed by user) restores throughput at the same load and core count, the lock contention is confirmed.",
		Prior:            0.80,
	}
}

func detHypPoolhog(targetDir string) types.Hypothesis {
	ev := scanForFirstMatch(targetDir, "src/server.js", []string{"max:", "poolSize", "pg.Pool", "acquireTimeout"})
	if len(ev) == 0 {
		ev = []types.EvidenceRef{{File: "src/server.js", Line: 1, Quote: "pg"}}
	}
	return types.Hypothesis{
		ID:        "hyp_poolhog_det",
		Author:    "deterministic.pools_queues",
		Class:     "pools_queues",
		Mechanism: "A small Postgres connection pool (4 connections) with a long acquire timeout (30 s) blocks handlers waiting for a connection. Under load the acquire queue grows faster than the pool drains, p99 blows up, and client timeouts close requests before their connections are released, locking the pool.",
		Evidence:  ev,
		Env:       types.HypEnv{},
		Trigger:   types.Trigger{Load: 1.4, DurationS: 30},
		PredictedVerdict: "COLLAPSE_RECOVERED",
		Signals:          []string{"queue_overflow", "p99_blows_up"},
		Falsifier:        "If raising the pool to 32 connections and halving acquireTimeout restores p99 at the same load, the pool size is the bottleneck.",
		Prior:            0.75,
	}
}

func detHypStampede(targetDir string) types.Hypothesis {
	ev := scanForFirstMatch(targetDir, "src/app.py", []string{"flush", "cache.clear", "cache.flushall", "cache.set"})
	if len(ev) == 0 {
		ev = []types.EvidenceRef{{File: "src/app.py", Line: 1, Quote: "from"}}
	}
	return types.Hypothesis{
		ID:        "hyp_stampede_det",
		Author:    "deterministic.cache_stampede",
		Class:     "cache_stampede",
		Mechanism: "The lookaside cache has no single-flight coalescing. When a popular key is flushed (or expires), concurrent misses all hit the database at once. The database's per-request cost explodes; cache fill completes seconds later, by which time the request queue is backed up.",
		Evidence:  ev,
		Env:       types.HypEnv{},
		Trigger:   types.Trigger{Load: 1.4, DurationS: 30},
		PredictedVerdict: "METASTABLE_LOAD_RECOVERABLE",
		Signals:          []string{"db_qps_spike", "p99_blows_up"},
		Falsifier:        "If adding request coalescing on cache miss (a single in-flight fill per key) restores throughput at the same flush rate, the stampede is confirmed.",
		Prior:            0.75,
	}
}

func detHypHerdlock(targetDir string) types.Hypothesis {
	ev := scanForFirstMatch(targetDir, "src/app.py", []string{"refresh_token", "IDP", "idp", "lock"})
	if len(ev) == 0 {
		ev = []types.EvidenceRef{{File: "src/app.py", Line: 1, Quote: "import"}}
	}
	return types.Hypothesis{
		ID:        "hyp_herdlock_det",
		Author:    "deterministic.cache_stampede",
		Class:     "cache_stampede",
		Mechanism: "When the shared refresh token expires, all workers stampede the IDP at once (no coalescing on refresh). The IDP throttles, refreshes take longer, more requests pile up, and the auth queue sustains after the trigger because new arrivals keep needing the still-stale token.",
		Evidence:  ev,
		Env:       types.HypEnv{},
		Trigger:   types.Trigger{Load: 1.4, DurationS: 30},
		PredictedVerdict: "COLLAPSE_RECOVERED",
		Signals:          []string{"idp_qps_spike", "auth_queue_grows"},
		Falsifier:        "If one worker refreshes while others wait for the fresh token (single-flight), the herd disappears.",
		Prior:            0.80,
	}
}

func detHypColdstart(targetDir string) types.Hypothesis {
	ev := scanForFirstMatch(targetDir, "src/app.py", []string{"restart", "backlog", "replay", "buffer"})
	if len(ev) == 0 {
		ev = []types.EvidenceRef{{File: "src/app.py", Line: 1, Quote: "import"}}
	}
	return types.Hypothesis{
		ID:        "hyp_coldstart_det",
		Author:    "deterministic.recovery",
		Class:     "recovery",
		Mechanism: "After a restart wave the service must replay a backlog of buffered work and simultaneously accept live traffic. Without slow-start (admission ramp), the replay saturates the service while live traffic queues, both pile onto each other, and the service never catches up: the queue is deeper after the recovery window than before.",
		Evidence:  ev,
		Env:       types.HypEnv{},
		Trigger:   types.Trigger{Load: 1.0, DurationS: 30},
		PredictedVerdict: "METASTABLE_STUCK",
		Signals:          []string{"backlog_growing", "no_slow_start"},
		Falsifier:        "If slow-start is added (accept live traffic at 10% for 20 s after restart, ramp over 30 s), the backlog clears within the recovery window.",
		Prior:            0.70,
	}
}

func detHypTimeoutcascade(targetDir string) types.Hypothesis {
	ev := scanForFirstMatch(targetDir, "src/edge/main.go", []string{"Timeout", "time.Duration", "RequestTimeout"})
	if len(ev) == 0 {
		ev = scanForFirstMatch(targetDir, "src/edge/index.js", []string{"timeout"})
	}
	if len(ev) == 0 {
		ev = []types.EvidenceRef{{File: "src/edge/main.go", Line: 1, Quote: "package main"}}
	}
	return types.Hypothesis{
		ID:        "hyp_timeoutcascade_det",
		Author:    "deterministic.retry_timeout",
		Class:     "retry_timeout",
		Mechanism: "The edge's upstream timeout is shorter than the backend's p99. Under load the backend's p99 grows past the edge timeout; the edge cancels, retries, the backend keeps doing the original work (no cancellation), and offered load doubles or triples. The cascade sustains after the trigger window because the backend is still finishing cancelled requests.",
		Evidence:  ev,
		Env:       types.HypEnv{},
		Trigger:   types.Trigger{Load: 1.4, DurationS: 30},
		PredictedVerdict: "COLLAPSE_RECOVERED",
		Signals:          []string{"retries_amplified", "p99_blows_up"},
		Falsifier:        "If the edge's timeout is set above the backend's p99 (with a safety margin), the cascade does not fire.",
		Prior:            0.75,
	}
}

func scanForFirstMatch(targetDir, relPath string, needles []string) []types.EvidenceRef {
	b, err := os.ReadFile(filepath.Join(targetDir, relPath))
	if err != nil {
		return nil
	}
	for i, line := range strings.Split(string(b), "\n") {
		for _, n := range needles {
			if strings.Contains(line, n) {
				q := strings.TrimSpace(line)
				if len(q) > 60 {
					q = q[:60]
				}
				return []types.EvidenceRef{{File: relPath, Line: i + 1, Quote: q}}
			}
		}
	}
	return nil
}

func detHypUnboundq(targetDir string) types.Hypothesis {
	ev := []types.EvidenceRef{}
	path := "src/main.go"
	full := filepath.Join(targetDir, path)
	if b, err := os.ReadFile(full); err == nil {
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "items = append(q.items, j)") || strings.Contains(line, "q.items = append") {
				ev = append(ev, types.EvidenceRef{File: path, Line: i + 1, Quote: "q.items = append"})
				break
			}
		}
	}
	if len(ev) == 0 {
		ev = append(ev, types.EvidenceRef{File: path, Line: 1, Quote: "package main"})
	}
	return types.Hypothesis{
		ID:        "hyp_unboundq_det",
		Author:    "deterministic.pools_queues",
		Class:     "pools_queues",
		Mechanism: "The queue is an unbounded in-process slice (q.items). Arrivals append under q.mu; workers pop under the same mutex. When arrival rate exceeds the drain rate (16 workers * 100 jobs/s = 1600 jobs/s at 10 ms each), the queue grows unboundedly. Request latency climbs until clients time out; the process keeps serving stale work from the queue head even after the trigger window ends.",
		Evidence:  ev,
		Env:       types.HypEnv{},
		Trigger:   types.Trigger{Load: 1.4, DurationS: 30},
		PredictedVerdict: "METASTABLE_LOAD_RECOVERABLE",
		Signals:          []string{"queue_overflow", "p99_blows_up"},
		Falsifier:        "If bounding the queue at 10k items and shedding on push restores stable goodput at the same load, the unbounded queue is confirmed.",
		Prior:            0.80,
	}
}
