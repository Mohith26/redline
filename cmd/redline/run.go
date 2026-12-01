// run.go implements `redline run <target> --profile fast --llm cassette`.
//
// It wires the state machine from internal/orch through the existing packages
// (intake, sandbox, traffic, probe, judge, search, fixer, report, replay) end
// to end. The database lives at runs/<inv-id>/state.db; artifacts go next to it.
//
// Design notes
//
//   - Each orch.State gets a StepFn closure that mutates a shared *runCtx;
//     resume.go persists the engine state after every step so --resume can
//     continue after a crash (Section 10).
//   - BUILD copies the target into runs/<inv>/worktree without any private
//     file (internal/intake private filter: answer key, calibration notes,
//     reference fix, .redline-private), then builds it with docker compose
//     plus a generated override: internal project network (no outbound
//     internet unless target.yaml opts in), investigation labels, and an
//     rl-lb ingress on 127.0.0.1 as the only published port (fleet.go).
//   - BASELINE and TEST run rl-load (found next to this binary or on $PATH)
//     with the Section 8.1 protocol; hypotheses come from the agents, the
//     search methods, or the generic extractor, never from the target name.
//   - FIX asks the Fixer agent for a patch, applies it to the worktree, and
//     rebuilds; VERIFY re-runs and re-traces on the fixed fleet.
//   - --budget runs=N,tokens=M is recorded on the investigation and reported
//     in runs/<inv>/budget.json; URL targets take the traffic-only path in
//     urlmode.go (Section 6.5).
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
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Mohith26/redline/internal/agents"
	"github.com/Mohith26/redline/internal/intake"
	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/levers"
	"github.com/Mohith26/redline/internal/llm"
	"github.com/Mohith26/redline/internal/orch"
	"github.com/Mohith26/redline/internal/sandbox"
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
	// Section 12.1 search methods, also the bench S1 arms. Default "team"
	// uses the full agent role split; "random" and "sweep" skip agents.
	methodFlag := fs.String("method", "team", "search method: random | sweep | single_agent | team | extractor")
	budgetRuns := fs.Int("budget-runs", 30, "experiment run budget for TEST (Section 14.3 default 30)")
	budgetFlag := fs.String("budget", "", "budget: N (runs) or runs=N,tokens=M; overrides --budget-runs/--budget-tokens for the keys it names")
	budgetTokens := fs.Int("budget-tokens", 400000, "LLM token budget for agent roles (Section 11.2); 0 = no cap")
	deadline := fs.Duration("deadline", 100*time.Minute, "hard wall-clock limit for the whole investigation")
	modelFlag := fs.String("model", "qwen2.5:7b", "local model for agent roles")
	detectOnly := fs.Bool("detect-only", false, "stop after TEST: skip edge trace, fixer and verify (bench detection cells)")
	exportScen := fs.String("export-scenarios", "", "after a confirmed finding, write a redline check scenarios file here (e.g. .redline/scenarios.yaml)")
	resumeInv := fs.String("resume", "", "resume investigation <inv-id> under --runs-dir after a crash or kill")
	redoFrom := fs.String("redo-from", "", "with --resume: re-run the investigation from this state (TEST, TRACE, FIX, VERIFY, or REPORT), e.g. after an infrastructure failure; earlier steps are kept, and TEST skips candidates already decided")
	ownToken := fs.String("ownership-token", "", "URL mode (Section 6.5): the challenge token published at the target")
	maxRPS := fs.Float64("max-rps", 0, "URL mode: raise the 50 RPS cap (up to 500, needs --i-own-this)")
	iOwnThis := fs.Bool("i-own-this", false, "URL mode: confirm ownership to allow --max-rps above 50")
	urlRate := fs.Float64("rate", 0, "URL mode: baseline RPS (default a quarter of the cap)")
	urlSLO := fs.Int("slo-ms", 500, "URL mode: SLO for goodput")
	codeAccessFlag := fs.String("code-access", "full", "what agents may read: full (source excerpts) or topology (ServiceMap and knob facts only; study S2)")
	replicasFlag := fs.Int("replicas", 0, "entry replicas behind rl-lb (0 = target.yaml replicas; 1 = the compose topology as written, no rl-lb)")
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	if targetRef == "" {
		return errors.New("usage: redline run <target> [--profile fast] [--llm cassette]")
	}
	switch *codeAccessFlag {
	case "full", "topology":
	default:
		return fmt.Errorf("--code-access must be full or topology, got %q", *codeAccessFlag)
	}
	bud, err := parseBudget(*budgetFlag, budgetSpec{Runs: *budgetRuns, Tokens: *budgetTokens})
	if err != nil {
		return err
	}
	_, isGitHub := intake.ParseGitHubURL(targetRef)
	if !isGitHub && (strings.HasPrefix(targetRef, "http://") || strings.HasPrefix(targetRef, "https://")) {
		// Section 6.5 URL mode: traffic only, ownership proof, hard caps.
		uctx, ustop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer ustop()
		th, src := judge.DefaultThresholds(), "built-in defaults"
		if p := judge.FindConfig("."); p != "" {
			if th, err = judge.LoadThresholds(p); err != nil {
				return err
			}
			src = p
		}
		fmt.Printf("redline: judge thresholds from %s\n", src)
		budgetSet := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "budget" || f.Name == "budget-runs" {
				budgetSet = true
			}
		})
		runs := 0
		if budgetSet {
			runs = bud.Runs
		}
		_, err := runURLMode(uctx, targetRef, urlModeOpts{
			RunsDir: *runsDir, OwnershipToken: *ownToken, MaxRPS: *maxRPS, IOwnThis: *iOwnThis,
			BaselineRPS: *urlRate, SLOMS: *urlSLO, Runs: runs, Thresholds: th, RLLoadGuard: true,
		})
		return err
	}
	if *ownToken != "" || *maxRPS != 0 || *iOwnThis {
		return errURLModeFlags
	}
	if *redoFrom != "" && *resumeInv == "" {
		return errors.New("--redo-from needs --resume <inv-id>")
	}
	// Section 6.1 intake: GitHub repo URL (cloned read-only), image
	// reference, compose file path, or local directory.
	src, err := intake.Materialize(context.Background(), targetRef, filepath.Join(*runsDir, ".sources"))
	if err != nil {
		return err
	}
	if src.Kind != "local" {
		fmt.Printf("redline: intake %s %s -> %s", src.Kind, src.Ref, src.Dir)
		if src.Commit != "" {
			fmt.Printf(" (commit %s)", src.Commit)
		}
		if src.Note != "" {
			fmt.Printf("; %s", src.Note)
		}
		fmt.Println()
	}
	targetRef = src.Dir

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var rc *runCtx

	if *resumeInv != "" {
		rc, err = openForResume(targetRef, *runsDir, *resumeInv)
		if err != nil {
			return err
		}
		fmt.Printf("redline: resuming %s (resume #%d) method=%s\n", rc.invID, rc.resumes, rc.method)
		if *redoFrom != "" {
			if err := rc.redoFrom(ctx, orch.State(strings.ToUpper(*redoFrom))); err != nil {
				cctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				rc.cleanup(cctx)
				cancel()
				return err
			}
		}
	} else {
		rc, err = newRunCtx(ctx, targetRef, *profile, *llmMode, *cassettePath, *runsDir)
		if err != nil {
			return err
		}
		rc.seed = *seedFlag
		rc.method = *methodFlag
		rc.runBudget = bud.Runs
		rc.tokenBudget = bud.Tokens
		rc.codeAccess = *codeAccessFlag
		setCodeAccess(rc.codeAccess)
		rc.exportScenarios = *exportScen
		rc.detectOnly = *detectOnly
		if *replicasFlag > 0 {
			rc.target.Replicas = *replicasFlag
		}
		rc.model = *modelFlag
		rc.startedAt = time.Now()
		switch rc.method {
		case "random", "sweep", "single_agent", "team", "extractor":
		default:
			return fmt.Errorf("unknown --method %q", rc.method)
		}
		methodSet := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "method" {
				methodSet = true
			}
		})
		if !methodSet && rc.llmMode == "none" {
			// The default method is the agent team, which needs a model. Without
			// one, run the labeled deterministic baseline instead; results are
			// recorded as method=extractor, never as team.
			rc.method = "extractor"
			fmt.Println("redline: --llm none and no --method: running the deterministic extractor baseline (method=extractor)")
		}
		if (rc.method == "team" || rc.method == "single_agent") && rc.llmMode == "none" {
			return fmt.Errorf("--method %s needs a model (--llm ollama or --llm cassette); use --method extractor for the deterministic baseline", rc.method)
		}
	}
	defer rc.close()
	if *resumeInv == "" {
		if err := rc.recordBudget(ctx); err != nil {
			return fmt.Errorf("record budget: %w", err)
		}
	}
	tokCap := "no cap"
	if rc.tokenBudget > 0 {
		tokCap = strconv.Itoa(rc.tokenBudget)
	}
	fmt.Printf("redline: budget runs=%d tokens=%s\n", rc.runBudget, tokCap)
	if p := judge.FindConfig("."); p != "" {
		th, err := judge.LoadThresholds(p)
		if err != nil {
			return err
		}
		rc.thresholds, rc.thresholdsSrc = th, p
	} else {
		rc.thresholds, rc.thresholdsSrc = judge.DefaultThresholds(), "built-in defaults (configs/judge.yaml not found)"
	}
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

	// Hard wall-clock limit for the investigation.
	runCtx, cancel := context.WithTimeout(ctx, *deadline)
	defer cancel()

	fmt.Printf("redline: investigation=%s target=%s profile=%s llm=%s\n", rc.invID, rc.targetDir, rc.profile, rc.llmMode)
	fmt.Printf("redline: state db at %s\n", rc.dbPath)

	o := &orch.Orchestrator{
		Store:  rc.store,
		Holder: fmt.Sprintf("orch-%d", os.Getpid()),
		Steps:  rc.withSave(rc.steps()),
	}

	final, err := o.RunToDone(runCtx, rc.invID, 32)
	fmt.Printf("redline: final state=%s\n", final)
	rc.reportBudget(string(final))
	if err != nil {
		return err
	}
	if final != orch.StateDone {
		return fmt.Errorf("investigation ended in state %s", final)
	}
	if err := rc.enrichScenarios(); err != nil {
		return fmt.Errorf("export scenarios: %w", err)
	}
	if rc.exportScenarios != "" && rc.finding != nil {
		fmt.Printf("redline: scenarios for redline check at %s\n", rc.exportScenarios)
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
	method       string // random | sweep | single_agent | team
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
	composeFile     string // compose.yaml path (points into worktree once stepBuild runs)
	composeOverride string // generated .redline/<inv>.yaml for labels
	projectName     string // docker compose --project-name
	entryHostPort   int    // host port the entry service publishes

	// MAP output.
	serviceMap types.ServiceMap

	// SUSPECT output.
	hypothesis       types.Hypothesis
	hypothesisSource string // "cassette" or "deterministic"

	// TEST output.
	confirmBaselineGoodput float64
	confirmBaselineP99MS   float64
	confirmVerdictCount    int // runs with the predicted bad verdict in 3 repeats
	confirmControlStable   int // control runs with STABLE verdict in 3 repeats
	triggerLoadMultiplier  float64
	escalationRan          bool // true iff escalation step 4 was performed in stepTest
	escalationBad          int  // bad verdicts at escalation step (0 or 1)

	// Lever plan (PLAN output; used by TEST and BASELINE).
	plan      leverPlan
	leversEnv *leverEnvState // fleet discovery + lever application state

	// Engine state (protocol.go, teststage.go, trace.go, fix.go).
	model           string
	provider        llm.Provider
	llmCalls        int
	llmTokens       int
	llmErrors       int
	thresholds      judge.Thresholds
	thresholdsSrc   string
	ncpu            float64
	trialSeq        int
	trials          []trialResult
	runsUsed        int
	runBudget       int
	candidates      []candidate
	modelLog        []modelCall
	outcomes        []hypOutcome
	finding         *hypOutcome
	fixRec          fixRecord
	verifyRec       verifyRecord
	edges           []leverEdge
	tuple           map[string]any
	safeNeighbor    map[string]any
	startedAt       time.Time
	firstConfirmRun int
	hostPorts       [2]int
	subnets         map[string]string // network -> explicit /24 (sandbox.AllocSubnets)
	exportScenarios string
	resumes         int
	tokenBudget     int
	detectOnly      bool   // entry (or rl-lb data) port, rl-lb control port
	codeAccess      string // full | topology (--code-access)

	// TRACE output.
	edgeMinLoad     float64
	edgeMapPath     string
	edgeMapGridRows int
	edgeMapGridCols int

	// FIX output.
	fixApplied   bool
	fixSource    string // "target_fix_patch" | "llm" | "none"
	fixPatchPath string

	// VERIFY output.
	verifyAccepted     bool
	verifyReason       string
	verifyAfterGoodput float64
	verifyAfterP99MS   float64
	verifyEdgeMoved    float64
	verifyAfterEdge    float64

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
	invID := newInvID()
	invRuns := filepath.Join(runsDir, invID)
	if err := os.MkdirAll(invRuns, 0o755); err != nil {
		return nil, err
	}
	ty, err := loadTargetConfig(absTarget, invRuns)
	if err != nil {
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
		args := rc.composeArgs("down", "-v", "--remove-orphans")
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
	if err := ensureWorktreeCompose(wt, rc.target); err != nil {
		return err
	}
	// Rewrite hard-coded host port bindings so multiple investigations (one
	// per worktree) can run concurrently without conflicting on host 8080.
	// Container ports stay the same; only the host side becomes ephemeral.
	// We walk the compose.yaml and replace lines like `ports: ["8080:8080"]`
	// with `ports: ["8080"]`. discoverEntryPort already reads the actual
	// bound port via `docker compose port`, so the rest of the pipeline is
	// insensitive to the change.
	if err := ephemeralizeHostPorts(rc.composeFile); err != nil {
		return fmt.Errorf("ephemeralize host ports: %w", err)
	}
	// Generate a compose override file so every service picks up our
	// investigation label; in fleet mode (replicas > 1) it also scales the
	// entry behind rl-lb (Section 7.2, fleet.go).
	var override string
	var err error
	if err := ensureLBImage(ctx); err != nil {
		return fmt.Errorf("rl-lb image: %w", err)
	}
	if len(rc.subnets) == 0 {
		if err := rc.allocSubnets(ctx, 0); err != nil {
			return fmt.Errorf("allocate subnets: %w", err)
		}
	}
	if rc.fleetMode() {
		override, err = rc.writeFleetOverride()
	} else {
		override, err = rc.writeSingleOverride()
	}
	if err != nil {
		return fmt.Errorf("compose override: %w", err)
	}
	rc.composeOverride = override
	// Section 7.2: toxiproxy in front of every dependency edge (L5-L7).
	if tox, missing, err := rc.writeToxiproxyOverride(); err != nil {
		return fmt.Errorf("toxiproxy override: %w", err)
	} else {
		if tox != "" {
			fmt.Printf("[BUILD] toxiproxy fronts dependencies (%s)\n", tox)
		}
		for _, m := range missing {
			fmt.Printf("[BUILD] dependency %s stays direct: no listening port found in the compose file\n", m)
		}
	}

	args := rc.composeArgs("build")
	if err := runCmd(ctx, "docker", args, nil, 15*time.Minute); err != nil {
		return fmt.Errorf("docker compose build: %w", err)
	}
	return nil
}

// isAnswerKey reports whether a path is a bench answer key, calibration
// note, or other default-private file (internal/intake.IsPrivateName), or
// build junk. Such files are never copied into the worktree and never shown
// to agents (spec 14.1: agents see the service code, never the answer key).
// Per-target extra private paths come from .redline-private; see
// isPrivateIn.
func isAnswerKey(p string) bool {
	b := strings.ToLower(filepath.Base(p))
	return intake.IsPrivateName(p) || b == "__pycache__" || strings.HasSuffix(b, ".pyc")
}

// isPrivateIn reports whether rel (relative to root) must stay out of the
// worktree, the extractor, and every agent prompt.
func isPrivateIn(f *intake.PrivateFilter, rel string) bool {
	return isAnswerKey(rel) || f.IsPrivate(rel)
}

// copyDir recursively copies src to dst. Symlinks are copied as regular files
// (we don't expect any in bench/targets). File modes are preserved (important
// for executable scripts and for Dockerfiles that rely on exec bits).
func copyDir(src, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	priv := intake.LoadPrivate(src)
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
		if isPrivateIn(priv, rel) {
			// The answer key and calibration notes never enter the
			// investigation's worktree, so nothing downstream can read them.
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			// Owner-writable even when the source is a read-only clone, so
			// FIX can patch the worktree.
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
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
			out, err := os.OpenFile(target, os.O_RDWR|os.O_CREATE|os.O_TRUNC, info.Mode().Perm()|0o200)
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
		out, err := os.OpenFile(target, os.O_RDWR|os.O_CREATE|os.O_TRUNC, info.Mode().Perm()|0o200)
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

// composeArgs builds `docker compose -f <file> [-f overrides...] --project-name <p> <subcmd...>`.
//
// A plain "build" first refreshes the content-addressed image cache
// (imagecache.go) and builds only services whose image tag is missing; when
// every image is cached it runs `config --quiet` instead (a no-op check), so
// BUILD and the FIX rebuild never rebuild unchanged code and never tag new
// code with an old hash.
func (rc *runCtx) composeArgs(subcmd ...string) []string {
	if len(subcmd) == 1 && subcmd[0] == "build" && rc.composeOverride != "" && rc.runsDir != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		toBuild, err := rc.prepareImageCache(ctx)
		cancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "redline: image cache disabled: %v\n", err)
			os.Remove(rc.imageOverridePath())
		} else if fileExists(rc.imageOverridePath()) {
			if len(toBuild) == 0 {
				fmt.Println("[BUILD] every service image is cached by content hash; nothing to build")
				subcmd = []string{"config", "--quiet"}
			} else {
				fmt.Printf("[BUILD] building %s (other images cached by content hash)\n", strings.Join(toBuild, ", "))
				subcmd = append([]string{"build"}, toBuild...)
			}
		}
	}
	args := []string{"compose", "-f", rc.composeFile}
	if rc.composeOverride != "" {
		args = append(args, "-f", rc.composeOverride)
		if rc.runsDir != "" && fileExists(rc.toxiOverridePath()) {
			args = append(args, "-f", rc.toxiOverridePath())
		}
		if rc.runsDir != "" && fileExists(rc.imageOverridePath()) {
			args = append(args, "-f", rc.imageOverridePath())
		}
	}
	args = append(args, "--project-name", rc.projectName)
	return append(args, subcmd...)
}

// -------- FLEET_UP --------

func (rc *runCtx) stepFleetUp(ctx context.Context) error {
	fmt.Println("[FLEET_UP] docker compose up -d")
	// Every Redline network has an explicit /24 outside Docker's default
	// pools; a concurrent investigation can still take the same /24 between
	// allocation and creation, so reallocate and retry on a subnet error.
	for attempt := 1; ; attempt++ {
		out, err := runCmdCombined(ctx, "docker", rc.composeArgs("up", "-d", "--remove-orphans"), 5*time.Minute)
		if err == nil {
			break
		}
		if !sandbox.IsSubnetError(out+err.Error()) || attempt >= 4 {
			return fmt.Errorf("docker compose up: %w: %s", err, tailStr(out, 800))
		}
		fmt.Printf("[FLEET_UP] subnet collision (%s); reallocating (attempt %d)\n", strings.TrimSpace(tailStr(out, 160)), attempt+1)
		_ = runCmd(ctx, "docker", rc.composeArgs("down", "--remove-orphans"), nil, 2*time.Minute)
		if err := rc.allocSubnets(ctx, attempt); err != nil {
			return err
		}
		if err := rc.writeOverrides(); err != nil {
			return err
		}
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
	svc, port := rc.ingress()
	out, err := runCmdOut(ctx, "docker", rc.composeArgs("port", svc, strconv.Itoa(port)), 30*time.Second)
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

// leverEnvState holds discovered fleet + the levers.Env used by Apply/Revert.
type leverEnvState struct {
	env *levers.Env
}

// discoverFleet runs `docker compose ps --format json` and builds a Fleet map
// keyed by service name -> []*sandbox.Container. The container IDs are the
// handles docker expects for update/pause/kill/etc.
func (rc *runCtx) discoverFleet(ctx context.Context) (map[string][]*sandbox.Container, error) {
	out, err := runCmdOut(ctx, "docker", rc.composeArgs("ps", "--format", "json"), 30*time.Second)
	if err != nil {
		return nil, err
	}
	fleet := map[string][]*sandbox.Container{}
	// `docker compose ps --format json` emits either one JSON object per line
	// (Docker Desktop 24+) or a single JSON array (older). Handle both.
	trim := strings.TrimSpace(out)
	if trim == "" {
		return fleet, nil
	}
	type composePS struct {
		Name    string `json:"Name"`
		ID      string `json:"ID"`
		Service string `json:"Service"`
		State   string `json:"State"`
	}
	addOne := func(e composePS) {
		if e.ID == "" || e.Service == "" {
			return
		}
		fleet[e.Service] = append(fleet[e.Service], &sandbox.Container{
			ID: e.ID, Name: e.Name, Alias: e.Service,
		})
	}
	if trim[0] == '[' {
		var arr []composePS
		if err := json.Unmarshal([]byte(trim), &arr); err != nil {
			return nil, fmt.Errorf("parse compose ps array: %w", err)
		}
		for _, e := range arr {
			addOne(e)
		}
		return fleet, nil
	}
	dec := json.NewDecoder(strings.NewReader(trim))
	for dec.More() {
		var e composePS
		if err := dec.Decode(&e); err != nil {
			return nil, fmt.Errorf("parse compose ps line: %w", err)
		}
		addOne(e)
	}
	for _, cs := range fleet {
		sort.Slice(cs, func(i, j int) bool { return cs[i].Name < cs[j].Name })
	}
	return fleet, nil
}

// -------- MAP --------

func (rc *runCtx) stepMap(ctx context.Context) error {
	fmt.Println("[MAP] intake.Draft on target source")
	// The extractor reads the investigation's worktree when it exists: it is
	// the copy with every private file already removed.
	src := rc.targetDir
	if rc.worktree != "" && fileExists(filepath.Join(rc.worktree, "compose.yaml")) {
		src = rc.worktree
	}
	sm, err := intake.Draft(src)
	if err != nil {
		return fmt.Errorf("intake.Draft: %w", err)
	}
	rc.serviceMap = sm
	fmt.Printf("[MAP] services=%d edges=%d routes=%d\n", len(sm.Services), len(sm.Edges), len(sm.Routes))
	return rc.putArtifact(ctx, "servicemap.json", sm)
}

// -------- SUSPECT --------

// suspectFilesFromMap returns the files that appear in the ServiceMap's knob
// evidence, deduplicated. These are the only files the agent prompt gets to
// see. Nothing switches on the target name.
func suspectFilesFromMap(sm types.ServiceMap) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range sm.Services {
		for _, k := range s.Knobs {
			file, _ := splitEvidenceFilePath(k.Evidence)
			if file == "" || seen[file] {
				continue
			}
			seen[file] = true
			out = append(out, file)
			if len(out) >= 5 {
				return out
			}
		}
	}
	return out
}

// suspectFilesFallbackScan walks a directory tree (default <targetDir>/src) and
// returns up to 5 source files. Used when the ServiceMap has no knob evidence
// yet (first invocation on an unfamiliar repo). Nothing switches on the target
// name; we scan everything we can see.
func suspectFilesFallbackScan(targetDir string) []string {
	var out []string
	priv := intake.LoadPrivate(targetDir)
	roots := []string{filepath.Join(targetDir, "src"), targetDir}
	for _, root := range roots {
		_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
			if err != nil || info == nil {
				return nil
			}
			if info.IsDir() {
				base := filepath.Base(p)
				if base == "vendor" || base == "node_modules" || base == ".git" {
					return filepath.SkipDir
				}
				return nil
			}
			rel, err := filepath.Rel(targetDir, p)
			if err != nil || isPrivateIn(priv, rel) {
				return nil
			}
			ext := filepath.Ext(rel)
			switch ext {
			case ".go", ".py", ".ts", ".js", ".mjs", ".hs", ".rs", ".java", ".kt", ".rb":
				out = append(out, rel)
			}
			if len(out) >= 5 {
				return io.EOF
			}
			return nil
		})
		if len(out) > 0 {
			return out
		}
	}
	return out
}

// splitEvidenceFilePath mirrors agents.splitEvidence but returns an empty
// string instead of (0). The helper is duplicated so cmd/redline does not
// depend on the internal/agents package just for a string split.
func splitEvidenceFilePath(ev string) (string, int) {
	i := strings.LastIndex(ev, ":")
	if i < 0 {
		return "", 0
	}
	n := 0
	for _, c := range ev[i+1:] {
		if c < '0' || c > '9' {
			return "", 0
		}
		n = n*10 + int(c-'0')
	}
	if n == 0 {
		return "", 0
	}
	return ev[:i], n
}

// shortHashCmd returns a stable 8-char FNV-1a digest. Duplicated from the
// agents package to avoid importing just for one helper.
func shortHashCmd(s string) string {
	const (
		offset32 uint32 = 0x811c9dc5
		prime32  uint32 = 0x01000193
	)
	h := offset32
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= prime32
	}
	const hex = "0123456789abcdef"
	var buf [8]byte
	for i := 0; i < 8; i++ {
		buf[7-i] = hex[h&0xf]
		h >>= 4
	}
	return string(buf[:])
}

// suspectRoleFromServiceMap maps the dominant knob kind in the ServiceMap to
// the matching suspect role. Priority order mirrors the extractor template
// priors: lock > queue > retry > pool > cache > timeout > memory > fan_out >
// lb_policy > health > recovery.
func suspectRoleFromServiceMap(sm types.ServiceMap) agents.Role {
	seen := map[string]int{}
	for _, s := range sm.Services {
		for _, k := range s.Knobs {
			seen[k.Kind]++
		}
	}
	order := []string{"lock", "queue", "retry", "pool", "cache", "timeout", "memory", "fan_out", "lb_policy", "health", "recovery"}
	for _, k := range order {
		if seen[k] == 0 {
			continue
		}
		switch k {
		case "lock":
			return agents.RoleSuspectLockCore
		case "queue", "pool", "fan_out":
			return agents.RoleSuspectPoolsQueues
		case "retry", "timeout":
			return agents.RoleSuspectRetryTimeout
		case "cache":
			return agents.RoleSuspectCacheStampede
		case "memory":
			return agents.RoleSuspectMemoryGC
		case "lb_policy", "health":
			return agents.RoleSuspectLBFailover
		case "recovery":
			return agents.RoleSuspectRecovery
		}
	}
	return agents.RoleSuspectRetryTimeout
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

// -------- TEST --------

// -------- TRACE --------

// -------- FIX --------

// -------- VERIFY --------

// -------- REPORT --------

// --- experiment runner: shells out to rl-load and classifies via judge ---

// --- small helpers ---

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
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
	if strings.TrimLeft(a, "-") == "detect-only" {
		return true
	}
	trim := strings.TrimLeft(a, "-")
	switch trim {
	case "keep-containers", "i-own-this":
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
	if isAnswerKey(path) || intake.IsPrivatePath(path) {
		return "", fmt.Errorf("%s is not readable by agents", filepath.Base(path))
	}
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

// portMappingRE matches a double-quoted port mapping entry in compose.yaml,
// e.g. "8080:8080" or "8080:8080/tcp". It only matches entries that have a
// host:container colon; container-only entries like "8080" are left alone.
var portMappingRE = regexp.MustCompile(`"\d+:\d+(/[a-z]+)?"`)

// ephemeralizeHostPorts rewrites `ports: ["H:C"]` to `ports: ["C"]` in the
// given compose.yaml. Only quoted "H:C" entries are rewritten; other syntaxes
// (long form, env expansion) are left alone. The rewrite is idempotent.
//
// Rationale: targets in bench/targets/* hard-code host port 8080, which
// prevents two investigations from sharing the Docker daemon. Making the
// host side ephemeral lets concurrent runs coexist; discoverEntryPort reads
// the real port back from `docker compose port`.
func ephemeralizeHostPorts(composePath string) error {
	b, err := os.ReadFile(composePath)
	if err != nil {
		return err
	}
	src := string(b)
	out := portMappingRE.ReplaceAllStringFunc(src, func(match string) string {
		// match looks like `"8080:8080"` - split on first colon.
		inner := match[1 : len(match)-1]
		i := strings.Index(inner, ":")
		if i < 0 {
			return match
		}
		container := inner[i+1:]
		return `"` + container + `"`
	})
	if out == src {
		return nil
	}
	return os.WriteFile(composePath, []byte(out), 0o644)
}

// fileExcerpts reads the files at absolute paths joined with root and returns
// a single string with "// path\n<contents>\n" per file.
func fileExcerpts(root string, rel []string) (string, error) {
	var sb strings.Builder
	priv := intake.LoadPrivate(root)
	for _, r := range rel {
		if isPrivateIn(priv, r) || intake.IsPrivatePath(filepath.Join(root, r)) {
			continue
		}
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

// loadTargetConfig reads the target's config (Section 6.2 order):
// target.yaml, then .redline/target.yaml, else a draft from the compose file
// or Dockerfile, written to <invRuns>/target.draft.yaml and printed.
func loadTargetConfig(absTarget, invRuns string) (targetYAML, error) {
	for _, p := range []string{filepath.Join(absTarget, "target.yaml"), filepath.Join(absTarget, ".redline", "target.yaml")} {
		if fileExists(p) {
			ty, err := readTargetYAML(p)
			if err != nil {
				return ty, fmt.Errorf("reading %s: %w", p, err)
			}
			return ty, nil
		}
	}
	draft, err := intake.DraftTargetYAML(absTarget)
	if err != nil {
		return targetYAML{}, fmt.Errorf("no target.yaml in %s: %w", absTarget, err)
	}
	p := filepath.Join(invRuns, "target.draft.yaml")
	if err := os.WriteFile(p, []byte(draft), 0o644); err != nil {
		return targetYAML{}, err
	}
	fmt.Printf("redline: no target.yaml; drafted %s from the compose file or Dockerfile (add .redline/target.yaml to control it)\n", p)
	return readTargetYAML(p)
}

// ensureWorktreeCompose makes the worktree have compose.yaml: other compose
// file names are copied to it, and a Dockerfile-only target gets a
// one-service compose file for its entry.
func ensureWorktreeCompose(wt string, ty targetYAML) error {
	if fileExists(filepath.Join(wt, "compose.yaml")) {
		return nil
	}
	for _, n := range []string{"compose.yml", "docker-compose.yaml", "docker-compose.yml"} {
		if b, err := os.ReadFile(filepath.Join(wt, n)); err == nil {
			return os.WriteFile(filepath.Join(wt, "compose.yaml"), b, 0o644)
		}
	}
	if fileExists(filepath.Join(wt, "Dockerfile")) {
		c := fmt.Sprintf("services:\n  %s:\n    build: .\n    ports: [\"%d\"]\n", ty.Entry, ty.Port)
		return os.WriteFile(filepath.Join(wt, "compose.yaml"), []byte(c), 0o644)
	}
	return fmt.Errorf("worktree %s has no compose file or Dockerfile", wt)
}

// runCmdCombined runs a command with a timeout and returns stdout+stderr.
func runCmdCombined(ctx context.Context, name string, args []string, timeout time.Duration) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := exec.CommandContext(cctx, name, args...).CombinedOutput()
	os.Stdout.Write(out)
	return string(out), err
}

// redoFrom rewinds a finished or failed investigation to state st (one of
// TEST, TRACE, FIX, VERIFY, REPORT; TEST continues with the undecided
// candidates). The orchestrator's step ids count completed
// visits, so the re-run steps get fresh ids (<inv>/FIX/2, ...) and the
// earlier records stay in the event log. The fleet is brought back up first,
// since the earlier process reaped it on exit.
func (rc *runCtx) redoFrom(ctx context.Context, st orch.State) error {
	switch st {
	case orch.StateTest, orch.StateTrace, orch.StateFix, orch.StateVerify, orch.StateReport:
	default:
		return fmt.Errorf("--redo-from must be TEST, TRACE, FIX, VERIFY, or REPORT, got %q", st)
	}
	inv, err := rc.store.GetInvestigation(ctx, rc.invID)
	if err != nil {
		return err
	}
	_ = rc.store.LogEvent(ctx, store.Event{InvestigationID: rc.invID, StepID: fmt.Sprintf("%s/redo/%d", rc.invID, time.Now().UnixNano()),
		State: string(st), Kind: "note", Details: map[string]any{"redo_from": string(st), "previous_state": inv.State}})
	if err := rc.store.UpdateState(ctx, rc.invID, string(st)); err != nil {
		return err
	}
	fmt.Printf("redline: redo from %s (was %s); bringing the fleet back up\n", st, inv.State)
	return rc.stepFleetUp(ctx)
}
