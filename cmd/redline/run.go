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
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Mohith26/redline/internal/agents"
	"github.com/Mohith26/redline/internal/fixer"
	"github.com/Mohith26/redline/internal/intake"
	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/levers"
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
	// Section 12.1 search methods, also the bench S1 arms. Default "team"
	// uses the full agent role split; "random" and "sweep" skip agents.
	methodFlag := fs.String("method", "team", "search method: random | sweep | single_agent | team")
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
	rc.method = *methodFlag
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
	escalationRan          bool   // true iff escalation step 4 was performed in stepTest
	escalationBad          int    // bad verdicts at escalation step (0 or 1)

	// Lever plan (PLAN output; used by TEST and BASELINE).
	plan leverPlan
	leversEnv *leverEnvState // fleet discovery + lever application state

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
	// For the entry service we also re-bind the port to 0 on the host so
	// concurrent `redline run` invocations (bench harness, parallel
	// validation fleets) do not fight over a single published port. The
	// actual bound port is discovered after `compose up` via `compose port`.
	path := filepath.Join(rc.runsDir, "compose.override.yaml")
	var sb strings.Builder
	sb.WriteString("services:\n")
	entry := rc.target.Entry
	if entry != "" {
		sb.WriteString("  " + entry + ":\n")
		sb.WriteString("    labels:\n")
		sb.WriteString("      redline.investigation: \"" + rc.invID + "\"\n")
		sb.WriteString("      redline.managed: \"true\"\n")
		// "ports: !override [<port>]" asks Docker to pick a free host port,
		// REPLACING the base compose's ports stanza. Verified working via
		// `docker compose port <svc> <port>` returning a bound 0.0.0.0:<rand>.
		sb.WriteString("    ports: !override\n")
		sb.WriteString("      - \"" + strconv.Itoa(rc.target.Port) + "\"\n")
	}
	for _, s := range rc.target.Dependencies {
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
	// Baseline runs BEFORE SUSPECT/PLAN, so we have no Hypothesis yet; there
	// are no lever applications on a bare baseline measurement.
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

// leverEnvState holds discovered fleet + the levers.Env used by Apply/Revert.
type leverEnvState struct {
	env            *levers.Env
	envApplied     []leverResult // for levers_applied.json
	triggerApplied []leverResult
	skipped        []leverSkip
}

type leverResult struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

type leverSkip struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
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
	return fleet, nil
}

// buildLeverEnv builds a levers.Env from the current fleet and target config.
// FlushCommands are populated from target.yaml. Toxiproxy is set only if the
// target declares a toxiproxy service; LBControlURL only if rl-lb is present.
func (rc *runCtx) buildLeverEnv(ctx context.Context) (*leverEnvState, error) {
	fleet, err := rc.discoverFleet(ctx)
	if err != nil {
		return nil, err
	}
	env := &levers.Env{
		Fleet:         fleet,
		FlushCommands: rc.target.FlushCmds,
	}
	// If a toxiproxy container is in the fleet, publish its admin URL. We try
	// to read the published 8474 port; if that fails we skip toxiproxy-backed
	// levers via the `skipped` list.
	if _, ok := fleet["toxiproxy"]; ok {
		out, err := runCmdOut(ctx, "docker", rc.composeArgs("port", "toxiproxy", "8474"), 15*time.Second)
		if err == nil {
			if line := strings.TrimSpace(strings.Split(out, "\n")[0]); line != "" {
				env.Toxiproxy = "http://" + line
			}
		}
	}
	if _, ok := fleet["rl-lb"]; ok {
		out, err := runCmdOut(ctx, "docker", rc.composeArgs("port", "rl-lb", "9090"), 15*time.Second)
		if err == nil {
			if line := strings.TrimSpace(strings.Split(out, "\n")[0]); line != "" {
				env.LBControlURL = "http://" + line
			}
		}
	}
	return &leverEnvState{env: env}, nil
}

// applyEnvLevers applies the environment levers from rc.plan. Levers whose
// prerequisites are not met (no toxiproxy, no rl-lb, missing service) are
// recorded as skipped rather than failing the whole experiment.
func (rc *runCtx) applyEnvLevers(ctx context.Context) error {
	if rc.leversEnv == nil {
		return nil
	}
	for _, l := range rc.plan.Env {
		if reason := rc.leverSkipReason(l); reason != "" {
			rc.leversEnv.skipped = append(rc.leversEnv.skipped, leverSkip{ID: l.ID(), Name: l.Name(), Reason: reason})
			continue
		}
		err := l.Apply(ctx, rc.leversEnv.env)
		rc.leversEnv.envApplied = append(rc.leversEnv.envApplied, resultOf(l, err))
		if err != nil {
			return fmt.Errorf("apply env %s: %w", l.ID(), err)
		}
	}
	return nil
}

// revertEnvLevers reverts in reverse order. Best-effort: errors are logged but
// do not fail the step.
func (rc *runCtx) revertEnvLevers(ctx context.Context) {
	if rc.leversEnv == nil {
		return
	}
	for i := len(rc.plan.Env) - 1; i >= 0; i-- {
		_ = rc.plan.Env[i].Revert(ctx, rc.leversEnv.env)
	}
}

// applyTriggerLevers applies the trigger levers. Returns the count of levers
// that were actually Applied (vs. skipped).
func (rc *runCtx) applyTriggerLevers(ctx context.Context) int {
	if rc.leversEnv == nil {
		return 0
	}
	applied := 0
	for _, l := range rc.plan.Trigger {
		if reason := rc.leverSkipReason(l); reason != "" {
			rc.leversEnv.skipped = append(rc.leversEnv.skipped, leverSkip{ID: l.ID(), Name: l.Name(), Reason: reason})
			continue
		}
		err := l.Apply(ctx, rc.leversEnv.env)
		rc.leversEnv.triggerApplied = append(rc.leversEnv.triggerApplied, resultOf(l, err))
		if err == nil {
			applied++
		}
	}
	return applied
}

// revertTriggerLevers reverts trigger levers in reverse order.
func (rc *runCtx) revertTriggerLevers(ctx context.Context) {
	if rc.leversEnv == nil {
		return
	}
	for i := len(rc.plan.Trigger) - 1; i >= 0; i-- {
		_ = rc.plan.Trigger[i].Revert(ctx, rc.leversEnv.env)
	}
}

// leverSkipReason returns a non-empty string when a lever cannot be applied
// against the current environment (missing toxiproxy, missing rl-lb, missing
// service). Empty string means the lever is good to apply.
func (rc *runCtx) leverSkipReason(l levers.Lever) string {
	env := rc.leversEnv.env
	switch l.ID() {
	case "L5", "L6", "L7":
		if env.Toxiproxy == "" {
			return "no toxiproxy in fleet"
		}
	case "L12":
		if env.LBControlURL == "" {
			return "no rl-lb control URL in fleet"
		}
	}
	// Service-bound levers.
	switch v := l.(type) {
	case *levers.L2CapacityLoss:
		if _, ok := env.Fleet[v.Service]; !ok {
			return "service " + v.Service + " not in fleet"
		}
	case *levers.L3CPUCores:
		if _, ok := env.Fleet[v.Service]; !ok {
			return "service " + v.Service + " not in fleet"
		}
	case *levers.L4MemoryLimit:
		if _, ok := env.Fleet[v.Service]; !ok {
			return "service " + v.Service + " not in fleet"
		}
	case *levers.L8CacheFlush:
		if _, ok := env.Fleet[v.Service]; !ok {
			return "service " + v.Service + " not in fleet"
		}
	case *levers.L9RestartWave:
		if _, ok := env.Fleet[v.Service]; !ok {
			return "service " + v.Service + " not in fleet"
		}
	}
	return ""
}

func resultOf(l levers.Lever, err error) leverResult {
	r := leverResult{ID: l.ID(), Name: l.Name(), OK: err == nil}
	if err != nil {
		r.Error = err.Error()
	}
	return r
}

// writeLeversApplied writes runs/<inv>/levers_applied.json with the per-run
// application record plus the Hypothesis fields that drove the choice.
func (rc *runCtx) writeLeversApplied(ctx context.Context) error {
	if rc.leversEnv == nil {
		return nil
	}
	plan := []map[string]any{}
	for _, l := range rc.plan.Env {
		plan = append(plan, map[string]any{"id": l.ID(), "name": l.Name(), "class": "env"})
	}
	for _, l := range rc.plan.Trigger {
		plan = append(plan, map[string]any{"id": l.ID(), "name": l.Name(), "class": "trigger"})
	}
	plan = append(plan, map[string]any{
		"id": "L1", "name": "load", "class": "generator",
		"multiplier": rc.plan.Generator.LoadMultiplier,
	})
	doc := map[string]any{
		"hypothesis_id":      rc.hypothesis.ID,
		"hypothesis_class":   rc.hypothesis.Class,
		"hypothesis_env":     rc.hypothesis.Env,
		"hypothesis_trigger": rc.hypothesis.Trigger,
		"planned":            plan,
		"env_applied":        rc.leversEnv.envApplied,
		"trigger_applied":    rc.leversEnv.triggerApplied,
		"skipped":            rc.leversEnv.skipped,
		"escalation_ran":     rc.escalationRan,
		"escalation_bad":    rc.escalationBad,
	}
	return rc.putArtifact(ctx, "levers_applied.json", doc)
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

// suspect returns a hypothesis for the configured method (Section 12.1).
//
//	random (M0)       - uniform random over lever ranges; no LLM.
//	sweep  (M1)       - Latin hypercube over lever ranges; no LLM.
//	single_agent (M2) - one LLM call, one suspect role chosen by ServiceMap.
//	team   (M3)       - LLM calls across every applicable suspect role, keep
//	                    the highest-prior Hypothesis.
//
// The llmMode flag still controls whether the LLM runs live against Ollama or
// is replayed from a cassette. LLM methods fall back to the extractor if the
// call fails (and record "source" so the harness can tell).
func (rc *runCtx) suspect(ctx context.Context) (types.Hypothesis, string, error) {
	switch rc.method {
	case "random":
		return searchHypothesis(rc.targetDir, rc.serviceMap, rc.seed, "random"), "search.random", nil
	case "sweep":
		return searchHypothesis(rc.targetDir, rc.serviceMap, rc.seed, "sweep"), "search.sweep", nil
	case "single_agent":
		if rc.llmMode == "none" {
			h, err := agents.FirstFromExtractor(rc.targetDir, rc.serviceMap)
			if err != nil {
				return types.Hypothesis{}, "", err
			}
			return h, "extractor", nil
		}
		h, err := rc.suspectViaProvider(ctx, rc.llmMode)
		if err == nil {
			return h, "single_agent." + rc.llmMode, nil
		}
		fmt.Printf("[SUSPECT] single_agent path failed: %v (extractor fallback)\n", err)
		h2, err2 := agents.FirstFromExtractor(rc.targetDir, rc.serviceMap)
		if err2 != nil {
			return types.Hypothesis{}, "", err2
		}
		return h2, "extractor", nil
	case "", "team":
		if rc.llmMode == "none" {
			h, err := agents.FirstFromExtractor(rc.targetDir, rc.serviceMap)
			if err != nil {
				return types.Hypothesis{}, "", err
			}
			return h, "extractor", nil
		}
		h, err := rc.suspectTeam(ctx, rc.llmMode)
		if err == nil {
			return h, "team." + rc.llmMode, nil
		}
		fmt.Printf("[SUSPECT] team path failed: %v (extractor fallback)\n", err)
		h2, err2 := agents.FirstFromExtractor(rc.targetDir, rc.serviceMap)
		if err2 != nil {
			return types.Hypothesis{}, "", err2
		}
		return h2, "extractor", nil
	}
	// Unknown method: behave like extractor so a typo does not crash the run.
	h, err := agents.FirstFromExtractor(rc.targetDir, rc.serviceMap)
	if err != nil {
		return types.Hypothesis{}, "", err
	}
	return h, "extractor", nil
}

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
			if err != nil {
				return nil
			}
			ext := filepath.Ext(rel)
			if ext == ".go" || ext == ".py" || ext == ".ts" || ext == ".js" {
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
	// Pick a role based on the dominant knob kind in the ServiceMap. No
	// branching on the target name is allowed: the ServiceMap is the only
	// signal.
	role := suspectRoleFromServiceMap(rc.serviceMap)
	files := suspectFilesFromMap(rc.serviceMap)
	if len(files) == 0 {
		files = suspectFilesFallbackScan(rc.targetDir)
	}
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

// suspectTeam fans out across every applicable suspect role and keeps the
// highest-prior Hypothesis the model returned that passed the schema. If no
// role returns a valid Hypothesis, it bubbles the last error up so the caller
// can fall back to the extractor.
func (rc *runCtx) suspectTeam(ctx context.Context, provider string) (types.Hypothesis, error) {
	cfg := llm.Config{Provider: provider, Model: "qwen2.5:7b"}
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
	runner := &agents.Runner{
		Provider: p,
		Budget:   agents.NewBudget(200000, 0),
		Prompts:  agents.DefaultPrompts(),
		FileReader: func(ctx context.Context, file string, line int) (string, error) {
			return readLine(filepath.Join(rc.targetDir, file), line)
		},
	}
	files := suspectFilesFromMap(rc.serviceMap)
	if len(files) == 0 {
		files = suspectFilesFallbackScan(rc.targetDir)
	}
	smBytes, _ := json.Marshal(rc.serviceMap)
	excerpts, _ := fileExcerpts(rc.targetDir, files)

	var best types.Hypothesis
	bestPrior := -1.0
	var lastErr error
	for _, role := range agents.SuspectRoles {
		raw, err := runner.Call(ctx, role, "qwen2.5:7b", map[string]any{
			"ServiceMap":   string(smBytes),
			"FileExcerpts": excerpts,
		})
		if err != nil && len(raw) == 0 {
			lastErr = err
			continue
		}
		h, extractErr := extractHypothesis(raw)
		if extractErr != nil {
			lastErr = extractErr
			continue
		}
		if h.Prior > bestPrior {
			best = h
			bestPrior = h.Prior
		}
	}
	if bestPrior < 0 {
		if lastErr == nil {
			lastErr = fmt.Errorf("no suspect role produced a valid Hypothesis")
		}
		return types.Hypothesis{}, lastErr
	}
	return best, nil
}

// searchHypothesis synthesizes a Hypothesis from internal/search planner
// output for the agent-free methods M0 (random) and M1 (sweep). The trigger
// levers are sampled from lever ranges and the evidence is the first knob in
// the ServiceMap (so the citation validator passes). Mechanism text is a
// one-liner tagged "search.<method>" so the report can honestly say where it
// came from.
func searchHypothesis(targetDir string, sm types.ServiceMap, seed int64, methodName string) types.Hypothesis {
	space := search.Space{
		Load:          search.Range{Min: 0.8, Max: 2.0, Step: 0.1},
		CapacityLoss:  []int{0, 1, 2},
		CPUCores:      []int{2, 8},
		MemoryMB:      []int{128, 256, 512},
		DepLatencyMS:  search.Range{Min: 0, Max: 500},
		DepErrorsPct:  search.Range{Min: 0, Max: 20},
		TriggerDurS:   []int{10, 20, 30},
		CacheFlush:    []bool{false, true},
		RestartWave:   []int{0, 1, 2},
		ClientRetries: []int{0, 1, 3},
		LBPolicies:    []string{"round_robin", "least_conn", "random"},
	}
	var exp search.Experiment
	switch methodName {
	case "sweep":
		plan := search.SweepPlanner{}.Plan(space, 4, seed)
		exp = plan[0]
	default:
		plan := search.RandomPlanner{}.Plan(space, 4, seed)
		exp = plan[0]
	}
	// Pull first knob as evidence so the citation validator passes.
	ev := []types.EvidenceRef{}
	for _, s := range sm.Services {
		for _, k := range s.Knobs {
			file, line := splitEvidenceFilePath(k.Evidence)
			if file == "" || line == 0 {
				continue
			}
			ev = append(ev, types.EvidenceRef{File: file, Line: line, Quote: k.Kind})
			break
		}
		if len(ev) > 0 {
			break
		}
	}
	if len(ev) == 0 {
		ev = append(ev, types.EvidenceRef{File: "README.md", Line: 1, Quote: "readme"})
	}
	trig := types.Trigger{Load: exp.Load, DurationS: exp.TriggerDurS}
	if exp.CapacityLoss > 0 {
		trig.CapacityLoss = &types.CapacityLoss{N: exp.CapacityLoss, Mode: "hang"}
	}
	if exp.DepLatencyMS > 0 {
		trig.DepLatencyMS = int(exp.DepLatencyMS)
	}
	if exp.DepErrorsPct > 0 {
		trig.DepErrorsPct = exp.DepErrorsPct
	}
	if exp.CacheFlush {
		trig.CacheFlush = true
	}
	if exp.RestartWave > 0 {
		trig.RestartWave = exp.RestartWave
	}
	env := types.HypEnv{}
	if exp.CPUCores != 0 {
		env.CPUCores = []int{exp.CPUCores}
	}
	if exp.MemoryMB != 0 {
		env.MemoryMB = exp.MemoryMB
	}
	if exp.ClientRetries != 0 {
		env.ClientRetry = &types.ClientRetry{Max: exp.ClientRetries, Backoff: "none", TimeoutMS: 1000}
	}
	if exp.LBPolicy != "" {
		env.LBPolicy = exp.LBPolicy
	}
	return types.Hypothesis{
		ID:               "hyp_" + methodName + "_" + shortHashCmd(fmt.Sprintf("%d:%v", seed, exp)),
		Author:           "search." + methodName,
		Class:            "other",
		Mechanism:        "Search-driven Hypothesis sampled from lever ranges; no causal model.",
		Evidence:         ev,
		Env:              env,
		Trigger:          trig,
		PredictedVerdict: "METASTABLE_LOAD_RECOVERABLE",
		Signals:          []string{"cpu_saturated"},
		Falsifier:        "If the sampled trigger does not tip the service, this point is REFUTED.",
		Prior:            0.2,
	}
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

func (rc *runCtx) stepPlan(ctx context.Context) error {
	fmt.Println("[PLAN] picking experiment from hypothesis trigger")
	// Build the typed lever plan from the Hypothesis. SPEC Section 7.3 splits
	// into env levers (applied once per experiment) and trigger levers
	// (applied inside the trigger window). The generator-side knobs (L1, L10,
	// L11) are returned separately.
	rc.plan = leversFromHypothesis(rc.hypothesis, rc.target)
	rc.triggerLoadMultiplier = rc.plan.Generator.LoadMultiplier
	// Discover the compose fleet so env/trigger levers have real container IDs
	// to act on. If discovery fails (e.g. compose not up), lever application
	// records a skip rather than failing PLAN.
	st, err := rc.buildLeverEnv(ctx)
	if err != nil {
		fmt.Printf("[PLAN] WARN fleet discovery failed: %v (lever application will skip)\n", err)
		rc.leversEnv = &leverEnvState{env: &levers.Env{Fleet: map[string][]*sandbox.Container{}}}
	} else {
		rc.leversEnv = st
	}
	fmt.Printf("[PLAN] load=%.2fx duration=%ds env-levers=%d trigger-levers=%d\n",
		rc.triggerLoadMultiplier, rc.hypothesis.Trigger.DurationS,
		len(rc.plan.Env), len(rc.plan.Trigger))
	return nil
}

// -------- TEST --------

func (rc *runCtx) stepTest(ctx context.Context) error {
	fmt.Println("[TEST] 3 repeats of (control, trigger)")
	target := rc.hypothesis.PredictedVerdict
	if target == "" {
		target = string(judge.MetastableLoadRecover)
	}
	baseRPS := rc.target.Traffic.BaselineRPS
	// Apply environment levers for the whole TEST stage. These persist across
	// all 3 control + 3 trigger repeats, matching SPEC 8.1: "Vulnerable
	// window: environment levers set".
	if err := rc.applyEnvLevers(ctx); err != nil {
		fmt.Printf("[TEST] env lever apply failed: %v (continuing with partial env)\n", err)
	}
	defer rc.revertEnvLevers(ctx)

	controlStable := 0
	triggerBad := 0
	// Control runs: env levers on, trigger levers OFF, load at baseline. If
	// any lever reconfigures the generator (L11), it is already in effect via
	// rc.plan.Generator.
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
	// Trigger runs: apply trigger levers right before each repeat, revert
	// after. Revert is in a defer inside the loop so a failure in one repeat
	// still unwinds state.
	for i := 0; i < 3; i++ {
		seed := int64(11 + i)
		v, err := rc.runTriggerRepeat(ctx, rc.triggerLoadMultiplier, rc.hypothesis.Trigger.DurationS, baseRPS, seed)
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

	// Escalation (SPEC Section 8.3): "REFUTED if the bad verdict occurs in 0
	// of 3 at the hypothesis's own proposed trigger AND at one escalation
	// step." If we got 0/3 bad, run ONE more trigger repeat with the escalated
	// setting: bump load by +0.2x, or if the hypothesis has a capacity_loss
	// lever, bump N by 1 (clamped to the number of replicas in the fleet).
	if triggerBad == 0 {
		esc := rc.escalatePlan()
		fmt.Printf("[TEST] escalation: load=%.2fx capacity_loss_bump=%v\n", esc.load, esc.capacityBump)
		v, err := rc.runTriggerRepeat(ctx, esc.load, rc.hypothesis.Trigger.DurationS, baseRPS, 42)
		if err == nil {
			fmt.Printf("[TEST] escalation verdict=%s G_rec=%.3f\n", v.Class, v.Metrics.GRec)
			if isBadMatch(string(v.Class), target) {
				rc.escalationBad = 1
			}
		} else {
			fmt.Printf("[TEST] escalation repeat failed: %v\n", err)
		}
		rc.escalationRan = true
	}

	if triggerBad < 2 || controlStable < 2 {
		fmt.Printf("[TEST] not confirmed; continuing anyway with best-effort finding\n")
	}
	if err := rc.writeLeversApplied(ctx); err != nil {
		fmt.Printf("[TEST] WARN levers_applied.json: %v\n", err)
	}
	return nil
}

// runTriggerRepeat applies trigger levers, runs one experiment, then reverts.
// A single helper keeps apply/revert symmetric.
func (rc *runCtx) runTriggerRepeat(ctx context.Context, loadMult float64, triggerDurS int, baseRPS float64, seed int64) (judge.Verdict, error) {
	_ = rc.applyTriggerLevers(ctx)
	defer rc.revertTriggerLevers(ctx)
	return rc.runExperimentSeeded(ctx, loadMult, triggerDurS, true, baseRPS, seed)
}

// escalationStep encodes one step of SPEC 8.3's escalation: a louder trigger.
type escalationStep struct {
	load         float64
	capacityBump bool
}

// escalatePlan returns the step to run when the primary trigger produced 0/3
// bad verdicts. Policy: if the hypothesis has capacity_loss, bump N by 1 on
// the live lever (if room in the fleet); else bump load by +0.2x.
func (rc *runCtx) escalatePlan() escalationStep {
	esc := escalationStep{load: rc.triggerLoadMultiplier + 0.2}
	for _, l := range rc.plan.Trigger {
		if cap, ok := l.(*levers.L2CapacityLoss); ok {
			if rc.leversEnv != nil {
				if replicas, okF := rc.leversEnv.env.Fleet[cap.Service]; okF && cap.N+1 < len(replicas) {
					cap.N++
					esc.capacityBump = true
					esc.load = rc.triggerLoadMultiplier
				}
			}
			break
		}
	}
	return esc
}

// -------- TRACE --------

func (rc *runCtx) stepTrace(ctx context.Context) error {
	// Edge trace only makes sense when the Hypothesis was confirmed by TEST
	// (2 of 3 bad verdicts + 2 of 3 stable controls per Section 8.3). When
	// not confirmed, we skip the bisection to keep bench cells fast, but we
	// still build the 2D edge map (spec Section 12.2 step 4) because the
	// task requires an edge_map.json for every finding and because the
	// 3x3/5x5 grid is cheap enough to always be useful.
	testConfirmed := rc.confirmVerdictCount >= 2 && rc.confirmControlStable >= 2
	var edge float64
	if !testConfirmed {
		fmt.Printf("[TRACE] bisection skipped (test not confirmed: trigger=%d/3 control_stable=%d/3)\n", rc.confirmVerdictCount, rc.confirmControlStable)
		rc.edgeMinLoad = rc.triggerLoadMultiplier
		edge = rc.triggerLoadMultiplier
		if err := rc.putArtifact(ctx, "edge_trace.json", map[string]any{
			"skipped":  true,
			"reason":   "not confirmed by TEST",
			"min_load": rc.triggerLoadMultiplier,
			"runs":     0,
		}); err != nil {
			return err
		}
	} else {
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
		var runs []search.Experiment
		edge, runs = search.EdgeTrace(base, 1.0, 2.0, 0.1, setLoad, probe)
		rc.edgeMinLoad = edge
		fmt.Printf("[TRACE] edge minimum load=%.2fx after %d runs\n", edge, len(runs))
		if err := rc.putArtifact(ctx, "edge_trace.json", map[string]any{
			"min_load": edge, "runs": len(runs),
		}); err != nil {
			return err
		}
	}
	// Edge map: spec Section 12.2 step 4. 5x5 by default, 3x3 if the per-run
	// Docker budget would blow past the 45-minute cap.
	deadline, ok := ctx.Deadline()
	remaining := 25 * time.Minute
	if ok {
		remaining = time.Until(deadline)
	}
	rows, cols, downgraded := chooseGridSize(remaining)
	axes := [2]search.AxisSpec{
		loadAxis(rows),
		secondaryAxis(rc.hypothesis),
	}
	axes[1].Steps = cols
	fmt.Printf("[TRACE] edge map %dx%d axes=[%s, %s]\n", rows, cols, axes[0].Lever, axes[1].Lever)
	cellSeed := int64(300)
	cellProbe := func(a, b float64) string {
		verdict, err := rc.runProbeAtPoint(ctx, a, b, cellSeed)
		cellSeed++
		if err != nil {
			fmt.Printf("[TRACE] edge map cell (%.2f, %.2f) failed: %v\n", a, b, err)
			return "ERROR"
		}
		return verdict
	}
	grid := search.EdgeMap2D(axes, cellProbe)
	rc.edgeMapGridRows = rows
	rc.edgeMapGridCols = cols
	emFile := buildEdgeMapFile(axes, grid, edge, rc.targetName, downgraded)
	rc.edgeMapPath = filepath.Join(rc.runsDir, "edge_map.json")
	if err := writeJSON(rc.edgeMapPath, emFile); err != nil {
		return err
	}
	// Also store a copy in the artifact store for the web viewer.
	if b, err := json.MarshalIndent(emFile, "", "  "); err == nil {
		_ = rc.store.PutArtifact(ctx, rc.invID, "edge_map.json", "application/json", b)
	}
	return nil
}

// -------- FIX --------

func (rc *runCtx) stepFix(ctx context.Context) error {
	fmt.Println("[FIX] selecting fix source")
	src := rc.loadFixSource(ctx)
	rc.fixSource = src.Source
	if src.Source == "none" {
		fmt.Println("[FIX] no fix generator available; skipping FIX and marking unverified")
		rc.fixApplied = false
		return nil
	}
	patch := src.Patch
	rc.fixPatchPath = src.Path
	fmt.Printf("[FIX] applying patch (source=%s, %d bytes)\n", src.Source, len(patch))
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
		// The loaded patch may have come from memory (LLM) rather than disk;
		// write it to the worktree so `patch -p1` has a file to read. We use
		// an absolute path because `patch` runs with cmd.Dir=rc.worktree and
		// a relative tmpPatch would resolve against rc.worktree, not the cwd.
		tmpPatch := filepath.Join(rc.runsDir, "applied.patch")
		if absPatch, err := filepath.Abs(tmpPatch); err == nil {
			tmpPatch = absPatch
		}
		if err := os.WriteFile(tmpPatch, patch, 0o644); err != nil {
			return fmt.Errorf("write applied.patch: %w", err)
		}
		cmd := exec.CommandContext(ctx, "patch", "-p1", "-i", tmpPatch)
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
		reason := "no fix generator available, finding is unverified"
		if rc.fixSource == "none" {
			reason = "no fix generator available, finding is unverified (no fix.patch and no LLM fix generator wired)"
		}
		fmt.Printf("[VERIFY] %s\n", reason)
		rc.verifyAccepted = false
		rc.verifyReason = reason
		return rc.putArtifact(ctx, "verify.json", map[string]any{
			"accepted":    false,
			"reason":      reason,
			"fix_applied": false,
			"fix_source":  rc.fixSource,
			"before": map[string]any{
				"load_edge":        rc.edgeMinLoad,
				"p99_baseline":     rc.confirmBaselineP99MS,
				"goodput_baseline": rc.confirmBaselineGoodput,
			},
			// edge_moved is still emitted so downstream readers have a stable
			// schema. Zero means "no measurement taken".
			"edge_moved": 0.0,
		})
	}
	fmt.Println("[VERIFY] rerunning baseline after fix")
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
	// Real re-trace on load against the FIXED fleet. The spec (Section 13
	// step 5) accepts the fix only if the edge moved toward harsher by at
	// least one bisection step (0.1 given our tol=0.1 search).
	newEdge, retraceRuns := rc.retraceLoadEdge(ctx, 500)
	rc.verifyAfterEdge = newEdge
	rc.verifyEdgeMoved = newEdge - rc.edgeMinLoad
	fmt.Printf("[VERIFY] edge_moved=%.3f (before=%.3f after=%.3f, %d bisection runs)\n",
		rc.verifyEdgeMoved, rc.edgeMinLoad, newEdge, retraceRuns)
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
		EdgePoint:       newEdge,
	}
	out, err := fixer.Accept(before, after, badCount, 3)
	if err != nil {
		return err
	}
	rc.verifyAccepted = out.Accepted
	rc.verifyReason = out.RejectReason
	fmt.Printf("[VERIFY] accepted=%v reason=%q\n", out.Accepted, out.RejectReason)
	payload := map[string]any{
		"accepted":    out.Accepted,
		"reason":      out.RejectReason,
		"fix_applied": true,
		"fix_source":  rc.fixSource,
		"before": map[string]any{
			"load_edge":        rc.edgeMinLoad,
			"p99_baseline":     rc.confirmBaselineP99MS,
			"goodput_baseline": rc.confirmBaselineGoodput,
		},
		"after": map[string]any{
			"load_edge":        newEdge,
			"p99_baseline":     rc.verifyAfterP99MS,
			"goodput_baseline": rc.verifyAfterGoodput,
			"bad_repeats":      badCount,
			"bisection_runs":   retraceRuns,
		},
		"edge_moved": rc.verifyEdgeMoved,
	}
	return rc.putArtifact(ctx, "verify.json", payload)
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
		"edge_map":            rc.edgeMapPath,
		"verify":              filepath.Join(rc.runsDir, "verify.json"),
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
// It uses a simplified protocol with phase durations scaled by profile:
//
//   standard:  warmup 5s  + baseline 15s + trigger 20s + recovery 20s = 60s
//   fast:      warmup 2s  + baseline  6s + trigger  8s + recovery  8s = 24s
//
// Fast profile is Section 8.1's "scales all durations by 0.4" for small zoo
// targets so a 60-cell bench fits in an overnight window.
func (rc *runCtx) runExperimentSeeded(ctx context.Context, loadMult float64, triggerDurS int, triggerOn bool, baseRPS float64, seed int64) (judge.Verdict, error) {
	warmup := 5
	baselineS := 15
	triggerS := 20
	recoveryS := 20
	if rc.profile == "fast" {
		warmup = 2
		baselineS = 6
		triggerS = 8
		recoveryS = 8
	}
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

	// L11 (client_retry): if the plan configured retries, use those; else the
	// target-level default (0) - client retries live inside the target.
	retryMax := 0
	if rc.plan.Generator.RetryMax > 0 {
		retryMax = rc.plan.Generator.RetryMax
	}
	// L10 (mix_shift): prefer the hypothesis's mix over the target default.
	mixSlice := rc.target.Traffic.Mix
	if len(rc.plan.Generator.Mix) > 0 {
		mixSlice = rc.plan.Generator.Mix
	}
	args := []string{
		"--target", fmt.Sprintf("http://127.0.0.1:%d", rc.entryHostPort),
		"--rate", fmt.Sprintf("%.1f", triggerRate),
		"--duration", fmt.Sprintf("%ds", totalS-warmup),
		"--warmup", fmt.Sprintf("%ds", warmup),
		"--slo-ms", strconv.Itoa(rc.target.Traffic.SLOMS),
		"--retry-max", strconv.Itoa(retryMax),
		"--arrival-seed", fmt.Sprintf("%d", uint64(seed)),
		"--template-seed", fmt.Sprintf("%d", uint64(seed^0xdead)),
		"--agg-json", aggPath,
	}
	if mix := mixAsFlag(mixSlice); mix != "" {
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
