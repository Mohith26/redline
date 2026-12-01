package harness

// runner.go: the S1 bench driver (spec Sections 12.1, 14.3, 14.4, 16.3).
//
// One cell = one `redline run <target> --method <m> --seed <s>` in a child
// process with its own runs dir. The runner is built for a long unattended
// run:
//
//   - single driver: an exclusive flock on <out>.lock; a second driver exits.
//   - resumable: a cell is skipped when the results file already has a
//     finished cell with the same key (target, method, seed, engine tree,
//     target tree, profile, budget, llm mode).
//   - parallel: up to Parallel cells at once; every cell acquires a machine
//     sandbox slot (notes/run/slot.sh) before its fleet starts, heartbeats it
//     every few minutes, and releases it when the child exits.
//   - bounded: per-cell timeout (SIGTERM so the engine reaps its own
//     containers, then SIGKILL, then a label-filtered docker cleanup).
//   - stop switch: touch <out>.stop and no new cell starts.
//
// Scoring (Found, mechanism_correct, false positives) reads truth.yaml here,
// after the child has exited (score.go).

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// CellSpec names one cell of the matrix.
type CellSpec struct {
	Target string `json:"target"`
	Method string `json:"method"`
	Seed   int    `json:"seed"`
}

func (c CellSpec) String() string { return fmt.Sprintf("%s/%s/s%d", c.Target, c.Method, c.Seed) }

// BenchConfig configures a bench run.
type BenchConfig struct {
	RepoRoot     string
	TargetsRoot  string
	Out          string
	RunsRoot     string
	Cells        []CellSpec
	Parallel     int
	SlotScript   string // "" disables slot coordination (tests only)
	SlotOwner    string
	Heartbeat    time.Duration
	CellTimeout  time.Duration
	Profile      string
	BudgetRuns   int
	AgentLLM     string // ollama | cassette (M2/M3); search methods always use none
	Model        string
	DetectOnly   bool
	ValidationIn string   // zoo_validation.json; bug targets without pass=true are skipped. "" = no gate.
	Binary       string   // prebuilt redline binary; "" = build from RepoRoot into RunsRoot/bin/<engine tree>
	ExtraArgs    []string // passed to every `redline run` (part of the resume key)
	Study        string
	Title        string
	Command      string
	Log          io.Writer
	// For tests: replace docker cleanup and environment probes.
	NoDocker bool
}

// CellResult is one row of results/S1.json.
type CellResult struct {
	Key              string         `json:"key"`
	Target           string         `json:"target"`
	Kind             string         `json:"kind"` // bug | control
	Method           string         `json:"method"`
	Seed             int            `json:"seed"`
	Status           string         `json:"status"` // done | timeout | error
	Error            string         `json:"error,omitempty"`
	InvestigationID  string         `json:"investigation_id"`
	RunsDir          string         `json:"runs_dir"`
	EngineCommit     string         `json:"engine_commit"`
	EngineDirty      bool           `json:"engine_dirty"`
	EngineTree       string         `json:"engine_tree"`
	TargetTree       string         `json:"target_tree"`
	Profile          string         `json:"profile"`
	BudgetRuns       int            `json:"budget_runs"`
	DetectOnly       bool           `json:"detect_only"`
	ExtraArgs        []string       `json:"extra_args,omitempty"`
	LLM              string         `json:"llm"`
	LLMPath          string         `json:"llm_path"`
	Model            string         `json:"model,omitempty"`
	CassettePath     string         `json:"cassette_path,omitempty"`
	CassetteSHA256   string         `json:"cassette_sha256,omitempty"`
	LLMCalls         int            `json:"llm_calls"`
	LLMErrors        int            `json:"llm_errors"`
	AgentCandidates  int            `json:"candidates"`
	FindingStatus    string         `json:"finding_status"`
	Verdicts         map[string]int `json:"verdicts"`
	TrialVerdicts    []string       `json:"trial_verdicts"`
	ConfirmedVerdict []string       `json:"confirmed_verdicts,omitempty"`
	ConfirmedClass   string         `json:"confirmed_class,omitempty"`
	Citations        []Evidence     `json:"confirmed_citations,omitempty"`
	Found            bool           `json:"found"`
	MechanismCorrect *bool          `json:"mechanism_correct"`
	MechanismNote    string         `json:"mechanism_note,omitempty"`
	FalsePositives   int            `json:"false_positives"`
	RunsUsed         int            `json:"runs_used"`
	RunsToFirstConf  *int           `json:"runs_to_first_confirmation"`
	TotalTrials      int            `json:"total_trials"`
	WallS            float64        `json:"wall_s"`
	Tokens           int            `json:"tokens"`
	USD              float64        `json:"usd"`
	Slot             string         `json:"slot,omitempty"`
	SlotWaitS        float64        `json:"slot_wait_s"`
	Validation       string         `json:"validation_gate,omitempty"`
	RLLBImage        string         `json:"rl_lb_image,omitempty"`
	StartedAt        string         `json:"started_at"`
	FinishedAt       string         `json:"finished_at"`
	Command          []string       `json:"command"`
	ChildLog         string         `json:"child_log"`
}

// Finished reports whether the cell counts as done for resume purposes.
// Errors are retried on the next launch; timeouts are a real outcome under
// the per-cell budget and are not retried.
func (c CellResult) Finished() bool { return c.Status == "done" || c.Status == "timeout" }

// InProgress is a cell currently running (for status).
type InProgress struct {
	CellSpec
	Slot      string `json:"slot"`
	StartedAt string `json:"started_at"`
	RunsDir   string `json:"runs_dir"`
	PID       int    `json:"driver_pid"`
}

// SkippedCell is a planned cell the gate refused to run.
type SkippedCell struct {
	CellSpec
	Reason string `json:"reason"`
}

// BenchFile is the on-disk results document.
type BenchFile struct {
	Study       string         `json:"study"`
	Title       string         `json:"title"`
	Command     string         `json:"command"`
	UpdatedAt   string         `json:"updated_at"`
	Environment map[string]any `json:"environment"`
	Plan        []CellSpec     `json:"plan"`
	PlanKeyInfo map[string]any `json:"plan_key"`
	Cells       []CellResult   `json:"cells"`
	Superseded  []CellResult   `json:"superseded_cells,omitempty"`
	InProgress  []InProgress   `json:"in_progress"`
	Skipped     []SkippedCell  `json:"skipped"`
}

// LoadBenchFile reads a results file; a missing file is an empty document.
func LoadBenchFile(path string) (*BenchFile, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &BenchFile{}, nil
	}
	if err != nil {
		return nil, err
	}
	var f BenchFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &f, nil
}

func (f *BenchFile) save(path string) error {
	f.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// cellKey identifies a cell for resume.
func cellKey(c CellSpec, engineTree, targetTree, profile string, budget int, llm string, detectOnly bool) string {
	return fmt.Sprintf("%s|%s|%d|e=%s|t=%s|%s|b%d|%s|d=%v", c.Target, c.Method, c.Seed, short(engineTree), short(targetTree), profile, budget, llm, detectOnly)
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// LLMFor returns the --llm mode used for a method.
func LLMFor(method, agentLLM string) string {
	switch method {
	case "single_agent", "team":
		if agentLLM == "" {
			return "ollama"
		}
		return agentLLM
	}
	return "none"
}

// ---- lock ----

// AcquireLock takes an exclusive, non-blocking flock on path. The lock is
// released by the kernel if the driver dies, so a crashed driver never blocks
// the next launch.
func AcquireLock(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		holder, _ := os.ReadFile(path)
		f.Close()
		return nil, fmt.Errorf("another bench driver holds %s (%s)", path, strings.TrimSpace(string(holder)))
	}
	_ = f.Truncate(0)
	_, _ = f.WriteAt([]byte(fmt.Sprintf("pid=%d started=%s\n", os.Getpid(), time.Now().Format(time.RFC3339))), 0)
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// LockHeld reports whether some process holds the lock at path, and its note.
func LockHeld(path string) (bool, string) {
	f, err := os.OpenFile(path, os.O_RDWR, 0o644)
	if err != nil {
		return false, ""
	}
	defer f.Close()
	note, _ := os.ReadFile(path)
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true, strings.TrimSpace(string(note))
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false, strings.TrimSpace(string(note))
}

// ---- git hashes ----

// EnginePathspec is what "the engine" means for resume keys: the code and
// configuration that `redline run` executes. The bench driver itself is
// excluded so harness edits do not invalidate finished cells.
var EnginePathspec = []string{"cmd", "internal", "configs", "schemas", "go.mod", "go.sum", ":(exclude)cmd/redline/bench.go"}

// TreeHash returns the git tree hash of the working-tree content under the
// pathspec (including uncommitted and untracked, non-ignored files), using a
// scratch index so the real index is untouched. prefix, if set, returns the
// subtree for that directory.
func TreeHash(repo, prefix string, pathspec ...string) (string, error) {
	tmp, err := os.CreateTemp("", "rl-bench-index-*")
	if err != nil {
		return "", err
	}
	idx := tmp.Name()
	tmp.Close()
	os.Remove(idx)
	defer os.Remove(idx)
	env := append(os.Environ(), "GIT_INDEX_FILE="+idx)
	var specs []string
	for _, p := range pathspec {
		if strings.HasPrefix(p, ":") {
			specs = append(specs, p)
			continue
		}
		if _, err := os.Stat(filepath.Join(repo, p)); err == nil {
			specs = append(specs, p)
		}
	}
	add := exec.Command("git", append([]string{"add", "-A", "--"}, specs...)...)
	add.Dir, add.Env = repo, env
	if out, err := add.CombinedOutput(); err != nil {
		return "", fmt.Errorf("git add: %v: %s", err, out)
	}
	args := []string{"write-tree"}
	if prefix != "" {
		args = append(args, "--prefix="+strings.TrimSuffix(prefix, "/")+"/")
	}
	wt := exec.Command("git", args...)
	wt.Dir, wt.Env = repo, env
	out, err := wt.Output()
	if err != nil {
		return "", fmt.Errorf("git write-tree: %v", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func gitOut(repo string, args ...string) string {
	c := exec.Command("git", args...)
	c.Dir = repo
	out, err := c.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// ---- environment (Section 16.3) ----

func cmdOut(timeout time.Duration, name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// Environment records Docker, Go, host and model versions.
func Environment(model string) map[string]any {
	env := map[string]any{
		"go_version":   runtime.Version(),
		"go_toolchain": cmdOut(10*time.Second, "go", "version"),
		"host_os":      runtime.GOOS + "/" + runtime.GOARCH,
		"host_cpus":    runtime.NumCPU(),
		"docker":       cmdOut(20*time.Second, "docker", "version", "--format", "client {{.Client.Version}} server {{.Server.Version}}"),
		"docker_vm":    cmdOut(20*time.Second, "docker", "info", "--format", "{{.NCPU}} cpus {{.MemTotal}} bytes {{.OperatingSystem}}"),
		"model":        model,
	}
	if model != "" {
		env["model_digest"] = ollamaDigest(model)
	}
	env["ollama_version"] = cmdOut(10*time.Second, "curl", "-s", "--max-time", "5", "http://localhost:11434/api/version")
	return env
}

func ollamaDigest(model string) string {
	raw := cmdOut(10*time.Second, "curl", "-s", "--max-time", "5", "http://localhost:11434/api/tags")
	var tags struct {
		Models []struct {
			Name   string `json:"name"`
			Digest string `json:"digest"`
		} `json:"models"`
	}
	if json.Unmarshal([]byte(raw), &tags) != nil {
		return ""
	}
	for _, m := range tags.Models {
		if m.Name == model {
			return m.Digest
		}
	}
	return ""
}

// ---- validation gate ----

// ValidationGate returns a function reporting whether a bug target may be
// benched: its zoo_validation.json entry must have pass=true (3 of 3 trigger,
// 3 of 3 baseline STABLE). Controls are not gated (spec: bench controls first).
func ValidationGate(path string) (func(target string, ak AnswerKey) (bool, string), error) {
	if path == "" {
		return func(string, AnswerKey) (bool, string) { return true, "" }, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Commit  string `json:"redline_commit"`
		Targets []struct {
			Name           string `json:"name"`
			Pass           bool   `json:"pass"`
			TriggerMatched int    `json:"trigger_matched_count"`
			BaselineStable int    `json:"baseline_stable_count"`
		} `json:"targets"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	return func(target string, ak AnswerKey) (bool, string) {
		if ak.Kind == "control" {
			return true, "control (not gated)"
		}
		for _, t := range doc.Targets {
			if t.Name == target {
				if t.Pass {
					return true, fmt.Sprintf("validated pass trigger %d/3 baseline %d/3 at %s", t.TriggerMatched, t.BaselineStable, short(doc.Commit))
				}
				return false, fmt.Sprintf("zoo validation not passed (trigger %d, baseline %d)", t.TriggerMatched, t.BaselineStable)
			}
		}
		return false, "no zoo validation entry"
	}, nil
}

// ---- driver ----

type driver struct {
	cfg        BenchConfig
	mu         sync.Mutex
	file       *BenchFile
	engineTree string
	engineHead string
	engineDirt bool
	binary     string
	logMu      sync.Mutex
}

func (d *driver) logf(format string, a ...any) {
	if d.cfg.Log == nil {
		return
	}
	d.logMu.Lock()
	defer d.logMu.Unlock()
	fmt.Fprintf(d.cfg.Log, "%s bench: %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, a...))
}

// RunBench runs the matrix. It returns after every planned cell is finished,
// skipped, or the context is cancelled / the stop file appears.
func RunBench(ctx context.Context, cfg BenchConfig) error {
	if cfg.Parallel < 1 {
		cfg.Parallel = 1
	}
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = 5 * time.Minute
	}
	if cfg.Profile == "" {
		cfg.Profile = "fast"
	}
	if cfg.BudgetRuns == 0 {
		cfg.BudgetRuns = 30
	}
	if cfg.Study == "" {
		cfg.Study = "S1"
	}
	unlock, err := AcquireLock(cfg.Out + ".lock")
	if err != nil {
		return err
	}
	defer unlock()

	d := &driver{cfg: cfg}
	d.engineTree, err = TreeHash(cfg.RepoRoot, "", EnginePathspec...)
	if err != nil {
		return fmt.Errorf("engine tree: %w", err)
	}
	d.engineHead = gitOut(cfg.RepoRoot, "rev-parse", "HEAD")
	d.engineDirt = gitOut(cfg.RepoRoot, append([]string{"status", "--porcelain", "--"}, EnginePathspec...)...) != ""
	if cfg.Binary != "" {
		d.binary = cfg.Binary
	} else {
		d.binary, err = buildEngine(ctx, cfg.RepoRoot, filepath.Join(cfg.RunsRoot, "bin", short(d.engineTree)))
		if err != nil {
			return err
		}
	}
	d.logf("engine HEAD %s tree %s dirty=%v binary %s", short(d.engineHead), short(d.engineTree), d.engineDirt, d.binary)

	f, err := LoadBenchFile(cfg.Out)
	if err != nil {
		return err
	}
	d.file = f
	f.Study, f.Title, f.Command = cfg.Study, cfg.Title, cfg.Command
	f.Plan = cfg.Cells
	f.InProgress = nil // a previous driver's in-flight cells died with it
	f.Skipped = nil
	f.PlanKeyInfo = map[string]any{"engine_commit": d.engineHead, "engine_tree": d.engineTree, "engine_dirty": d.engineDirt,
		"profile": cfg.Profile, "budget_runs": cfg.BudgetRuns, "agent_llm": cfg.AgentLLM, "model": cfg.Model,
		"detect_only": cfg.DetectOnly, "parallel": cfg.Parallel, "cell_timeout_s": cfg.CellTimeout.Seconds(),
		"validation_gate": cfg.ValidationIn, "extra_args": cfg.ExtraArgs}
	if !cfg.NoDocker {
		f.Environment = Environment(cfg.Model)
	}
	if err := f.save(cfg.Out); err != nil {
		return err
	}

	gate, err := ValidationGate(cfg.ValidationIn)
	if err != nil {
		return fmt.Errorf("validation gate: %w", err)
	}

	type job struct {
		spec       CellSpec
		key        string
		targetTree string
		ak         AnswerKey
		gate       string
	}
	var jobs []job
	treeCache := map[string]string{}
	for _, c := range cfg.Cells {
		tdir := filepath.Join(cfg.TargetsRoot, c.Target)
		ak, err := LoadAnswerKey(tdir)
		if err != nil {
			d.skip(c, "no answer key: "+err.Error())
			continue
		}
		ok, why := gate(c.Target, ak)
		if !ok {
			d.skip(c, why)
			continue
		}
		tt, seen := treeCache[c.Target]
		if !seen {
			rel, _ := filepath.Rel(cfg.RepoRoot, tdir)
			tt, err = TreeHash(cfg.RepoRoot, rel, rel)
			if err != nil {
				d.skip(c, "target tree: "+err.Error())
				continue
			}
			treeCache[c.Target] = tt
		}
		key := cellKey(c, d.engineTree, tt, cfg.Profile, cfg.BudgetRuns, LLMFor(c.Method, cfg.AgentLLM), cfg.DetectOnly)
		if len(cfg.ExtraArgs) > 0 {
			key += "|x=" + strings.Join(cfg.ExtraArgs, " ")
		}
		if d.finished(key) {
			continue
		}
		jobs = append(jobs, job{c, key, tt, ak, why})
	}
	d.mu.Lock()
	_ = d.file.save(cfg.Out)
	d.mu.Unlock()
	d.logf("plan %d cells, %d to run now, %d skipped by gate", len(cfg.Cells), len(jobs), len(d.file.Skipped))

	q := make(chan job)
	var wg sync.WaitGroup
	for w := 0; w < cfg.Parallel; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			if !cfg.NoDocker && w > 0 {
				// Stagger workers so parallel fleets do not build at the same instant.
				select {
				case <-time.After(time.Duration(w) * 45 * time.Second):
				case <-ctx.Done():
				}
			}
			for j := range q {
				res := d.runCell(ctx, j.spec, j.key, j.targetTree, j.ak)
				res.Validation = j.gate
				d.record(res)
			}
		}(w)
	}
	for i, j := range jobs {
		if ctx.Err() != nil || d.stopped() {
			d.logf("stop requested; %d cells not started", len(jobs)-i)
			break
		}
		select {
		case q <- j:
		case <-ctx.Done():
		}
	}
	close(q)
	wg.Wait()
	d.logf("done")
	return ctx.Err()
}

func (d *driver) stopped() bool {
	_, err := os.Stat(d.cfg.Out + ".stop")
	return err == nil
}

func (d *driver) skip(c CellSpec, why string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.file.Skipped = append(d.file.Skipped, SkippedCell{c, why})
	d.logf("skip %s: %s", c, why)
}

func (d *driver) finished(key string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.file.Cells {
		if c.Key == key && c.Finished() {
			return true
		}
	}
	return false
}

// record stores a finished cell. An older cell for the same (target, method,
// seed) with a different key (engine or target changed) moves to
// superseded_cells; an older errored attempt with the same key is replaced.
func (d *driver) record(res CellResult) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var keep []CellResult
	for _, c := range d.file.Cells {
		same := c.Target == res.Target && c.Method == res.Method && c.Seed == res.Seed
		switch {
		case same && c.Key == res.Key:
			// replaced (retry of an errored attempt)
		case same && res.Finished():
			d.file.Superseded = append(d.file.Superseded, c)
		default:
			keep = append(keep, c)
		}
	}
	d.file.Cells = append(keep, res)
	var ip []InProgress
	for _, p := range d.file.InProgress {
		if !(p.Target == res.Target && p.Method == res.Method && p.Seed == res.Seed) {
			ip = append(ip, p)
		}
	}
	d.file.InProgress = ip
	if err := d.file.save(d.cfg.Out); err != nil {
		d.logf("save: %v", err)
	}
	mc := "-"
	if res.MechanismCorrect != nil {
		mc = strconv.FormatBool(*res.MechanismCorrect)
	}
	d.logf("<<< %s status=%s finding=%s found=%v mech=%s fp=%d runs=%d wall=%.0fs tokens=%d inv=%s %s",
		CellSpec{res.Target, res.Method, res.Seed}, res.Status, res.FindingStatus, res.Found, mc, res.FalsePositives, res.RunsUsed, res.WallS, res.Tokens, res.InvestigationID, res.Error)
}

func (d *driver) markInProgress(p InProgress) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.file.InProgress = append(d.file.InProgress, p)
	_ = d.file.save(d.cfg.Out)
}

// ---- slots ----

func (d *driver) acquireSlot(ctx context.Context, owner string) (string, error) {
	if d.cfg.SlotScript == "" {
		return "none", nil
	}
	out, err := exec.CommandContext(ctx, d.cfg.SlotScript, "acquire", owner).Output()
	if err != nil {
		return "", fmt.Errorf("slot acquire: %w", err)
	}
	s := strings.TrimSpace(string(out))
	if _, err := strconv.Atoi(s); err != nil {
		return "", fmt.Errorf("slot acquire returned %q", s)
	}
	return s, nil
}

func (d *driver) slotCmd(verb, slot string) {
	if d.cfg.SlotScript == "" || slot == "" || slot == "none" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, d.cfg.SlotScript, verb, slot).Run()
}

// ---- one cell ----

func (d *driver) runCell(ctx context.Context, c CellSpec, key, targetTree string, ak AnswerKey) CellResult {
	cfg := d.cfg
	llm := LLMFor(c.Method, cfg.AgentLLM)
	res := CellResult{Key: key, Target: c.Target, Kind: ak.Kind, Method: c.Method, Seed: c.Seed,
		EngineCommit: d.engineHead, EngineDirty: d.engineDirt, EngineTree: d.engineTree, TargetTree: targetTree,
		Profile: cfg.Profile, BudgetRuns: cfg.BudgetRuns, DetectOnly: cfg.DetectOnly, LLM: llm, Verdicts: map[string]int{}}
	stamp := time.Now().Format("20060102-150405")
	runsDir, _ := filepath.Abs(filepath.Join(cfg.RunsRoot, c.Target, c.Method, fmt.Sprintf("s%d-%s", c.Seed, stamp)))
	res.RunsDir = runsDir
	if err := os.MkdirAll(runsDir, 0o755); err != nil {
		res.Status, res.Error = "error", err.Error()
		return res
	}
	res.ChildLog = filepath.Join(runsDir, "child.log")

	// Slot first: the fleet must not start without one.
	waitStart := time.Now()
	owner := fmt.Sprintf("bench-%s-%s-s%d", c.Target, c.Method, c.Seed)
	d.logf("wait slot for %s", c)
	slot, err := d.acquireSlot(ctx, owner)
	res.SlotWaitS = round1(time.Since(waitStart).Seconds())
	if err != nil {
		res.Status, res.Error = "error", err.Error()
		return res
	}
	res.Slot = slot
	defer d.slotCmd("release", slot)
	hbCtx, hbStop := context.WithCancel(ctx)
	defer hbStop()
	go func() {
		t := time.NewTicker(cfg.Heartbeat)
		defer t.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-t.C:
				d.slotCmd("heartbeat", slot)
			}
		}
	}()
	if !cfg.NoDocker {
		res.RLLBImage = cmdOut(10*time.Second, "docker", "image", "inspect", "redline-rl-lb:engine", "--format", "{{.Id}} {{.Created}}")
	}

	tdir, _ := filepath.Abs(filepath.Join(cfg.TargetsRoot, c.Target))
	args := []string{"run", tdir, "--profile", cfg.Profile, "--method", c.Method, "--llm", llm,
		"--seed", strconv.Itoa(c.Seed), "--runs-dir", runsDir, "--budget-runs", strconv.Itoa(cfg.BudgetRuns)}
	if llm != "none" && cfg.Model != "" {
		args = append(args, "--model", cfg.Model)
	}
	if cfg.DetectOnly {
		args = append(args, "--detect-only")
	}
	args = append(args, cfg.ExtraArgs...)
	res.ExtraArgs = cfg.ExtraArgs
	if cfg.CellTimeout > 10*time.Minute {
		// Let the engine stop itself (and reap) a few minutes before the hard kill.
		args = append(args, "--deadline", (cfg.CellTimeout - 5*time.Minute).String())
	}
	res.Command = append([]string{d.binary}, args...)
	switch {
	case llm == "ollama":
		res.Model = cfg.Model
		res.LLMPath = "ollama live (" + cfg0(cfg.Model) + "), calls recorded to <runs_dir>/<investigation>/cassette.json"
	case llm == "cassette":
		res.Model = cfg.Model
		res.LLMPath = "cassette replay (no live model calls)"
	default:
		res.LLMPath = "no model (search or extractor method)"
	}

	d.markInProgress(InProgress{CellSpec: c, Slot: slot, StartedAt: time.Now().Format(time.RFC3339), RunsDir: runsDir, PID: os.Getpid()})
	d.logf(">>> %s slot=%s waited=%.0fs runs_dir=%s", c, slot, res.SlotWaitS, runsDir)
	start := time.Now()
	res.StartedAt = start.UTC().Format(time.RFC3339)

	logf, err := os.Create(res.ChildLog)
	if err != nil {
		res.Status, res.Error = "error", err.Error()
		return res
	}
	defer logf.Close()
	cctx, cancel := context.WithTimeout(ctx, cfg.CellTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, d.binary, args...)
	cmd.Dir = cfg.RepoRoot
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 3 * time.Minute
	runErr := cmd.Run()
	res.WallS = round1(time.Since(start).Seconds())
	res.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	timedOut := errors.Is(cctx.Err(), context.DeadlineExceeded)

	res.InvestigationID = findInvestigation(runsDir, res.ChildLog)
	if !cfg.NoDocker && res.InvestigationID != "" {
		reapInvestigation(res.InvestigationID)
	}
	sumErr := d.readSummary(&res, ak)
	switch {
	case timedOut:
		res.Status = "timeout"
		res.Error = fmt.Sprintf("cell timeout %s", cfg.CellTimeout)
	case ctx.Err() != nil:
		res.Status, res.Error = "error", "driver cancelled"
	case runErr != nil:
		res.Status = "error"
		res.Error = fmt.Sprintf("redline run: %v: %s", runErr, tailFile(res.ChildLog, 400))
	case sumErr != nil:
		res.Status, res.Error = "error", "summary: "+sumErr.Error()
	default:
		res.Status = "done"
	}
	return res
}

func round1(x float64) float64 { return float64(int64(x*10+0.5)) / 10 }

func findInvestigation(runsDir, logPath string) string {
	if f, err := os.Open(logPath); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			l := sc.Text()
			if i := strings.Index(l, "investigation="); i >= 0 && strings.HasPrefix(l, "redline:") {
				rest := l[i+len("investigation="):]
				if j := strings.IndexByte(rest, ' '); j > 0 {
					rest = rest[:j]
				}
				return rest
			}
		}
	}
	ents, _ := os.ReadDir(runsDir)
	for _, e := range ents {
		if e.IsDir() && e.Name() != "bin" {
			return e.Name()
		}
	}
	return ""
}

// reapInvestigation removes any container, network, or volume left behind by
// one investigation (label redline.investigation=<id>). The engine reaps on a
// normal exit; this covers SIGKILL after a timeout.
func reapInvestigation(inv string) {
	filter := "label=redline.investigation=" + inv
	ids := strings.Fields(cmdOut(30*time.Second, "docker", "ps", "-aq", "--filter", filter))
	if len(ids) > 0 {
		_ = cmdOut(2*time.Minute, "docker", append([]string{"rm", "-f", "-v"}, ids...)...)
	}
	nets := strings.Fields(cmdOut(30*time.Second, "docker", "network", "ls", "-q", "--filter", filter))
	if len(nets) > 0 {
		_ = cmdOut(time.Minute, "docker", append([]string{"network", "rm"}, nets...)...)
	}
	vols := strings.Fields(cmdOut(30*time.Second, "docker", "volume", "ls", "-q", "--filter", filter))
	if len(vols) > 0 {
		_ = cmdOut(time.Minute, "docker", append([]string{"volume", "rm"}, vols...)...)
	}
}

func tailFile(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	s := string(b)
	if len(s) > n {
		s = s[len(s)-n:]
	}
	return strings.ReplaceAll(strings.TrimSpace(s), "\n", " | ")
}

// summaryDoc is the subset of runs/<inv>/summary.json the runner reads.
type summaryDoc struct {
	InvestigationID   string `json:"investigation_id"`
	Status            string `json:"status"`
	FindingHypothesis *struct {
		Class    string `json:"class"`
		Evidence []struct {
			File string `json:"file"`
			Line int    `json:"line"`
		} `json:"evidence"`
	} `json:"finding_hypothesis"`
	Candidates      int    `json:"candidates"`
	LLMCalls        int    `json:"llm_calls"`
	LLMTokens       int    `json:"llm_tokens"`
	LLMErrors       int    `json:"llm_errors"`
	Model           string `json:"model"`
	TestRunsUsed    int    `json:"test_runs_used"`
	RunsToFirstConf int    `json:"runs_to_first_confirmation"`
	TotalTrials     int    `json:"total_trials"`
	Trials          []struct {
		Verdict string `json:"verdict"`
	} `json:"trials"`
	FindingPath string `json:"finding_path"`
}

func (d *driver) readSummary(res *CellResult, ak AnswerKey) error {
	if res.InvestigationID == "" {
		return errors.New("no investigation id")
	}
	invDir := filepath.Join(res.RunsDir, res.InvestigationID)
	b, err := os.ReadFile(filepath.Join(invDir, "summary.json"))
	if err != nil {
		return err
	}
	var s summaryDoc
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	res.FindingStatus = s.Status
	res.AgentCandidates = s.Candidates
	res.LLMCalls, res.LLMErrors, res.Tokens = s.LLMCalls, s.LLMErrors, s.LLMTokens
	res.USD = 0 // local model or no model: Section 3.1, no paid APIs
	res.RunsUsed = s.TestRunsUsed
	res.TotalTrials = s.TotalTrials
	for _, t := range s.Trials {
		res.TrialVerdicts = append(res.TrialVerdicts, t.Verdict)
		res.Verdicts[t.Verdict]++
	}
	in := ScoreInput{Method: res.Method, FindingStatus: s.Status}
	if s.FindingHypothesis != nil {
		in.HypClass = s.FindingHypothesis.Class
		for _, e := range s.FindingHypothesis.Evidence {
			in.Evidence = append(in.Evidence, Evidence{File: e.File, Line: e.Line})
		}
	}
	if confirmedStatus(s.Status) {
		res.ConfirmedClass = in.HypClass
		res.Citations = in.Evidence
		if n := s.RunsToFirstConf; n > 0 {
			res.RunsToFirstConf = &n
		}
		if s.FindingPath != "" {
			if fb, err := os.ReadFile(s.FindingPath); err == nil {
				var f struct {
					Confirmations []struct {
						VerdictClass string `json:"verdict_class"`
					} `json:"confirmations"`
				}
				if json.Unmarshal(fb, &f) == nil {
					for _, c := range f.Confirmations {
						in.ConfirmedVerdict = append(in.ConfirmedVerdict, c.VerdictClass)
					}
				}
			}
		}
	}
	res.ConfirmedVerdict = in.ConfirmedVerdict
	sc := Score(ak, in)
	res.Found, res.MechanismCorrect, res.MechanismNote, res.FalsePositives = sc.Found, sc.MechanismCorrect, sc.MechanismNote, sc.FalsePositives
	if res.LLM == "ollama" {
		cp := filepath.Join(invDir, "cassette.json")
		if cb, err := os.ReadFile(cp); err == nil {
			h := sha256.Sum256(cb)
			res.CassettePath, res.CassetteSHA256 = cp, hex.EncodeToString(h[:])
		}
	}
	if res.LLM != "none" && s.Model != "" {
		res.Model = s.Model // what the engine actually used
		res.LLMPath = strings.Replace(res.LLMPath, "("+cfg0(d.cfg.Model)+")", "("+s.Model+")", 1)
	}
	return nil
}

// buildEngine builds redline and rl-load into dir (rl-load next to redline is
// where the engine looks first).
func buildEngine(ctx context.Context, repo, dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	abs, _ := filepath.Abs(dir)
	for _, p := range [][2]string{{"redline", "./cmd/redline"}, {"rl-load", "./cmd/rl-load"}} {
		c := exec.CommandContext(ctx, "go", "build", "-o", filepath.Join(abs, p[0]), p[1])
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			return "", fmt.Errorf("go build %s: %v: %s", p[1], err, out)
		}
	}
	return filepath.Join(abs, "redline"), nil
}

// ---- status ----

// Status renders a progress report from the results file only.
func Status(out string, w io.Writer) error {
	f, err := LoadBenchFile(out)
	if err != nil {
		return err
	}
	held, note := LockHeld(out + ".lock")
	fmt.Fprintf(w, "%s (%s) updated %s\n", out, f.Study, f.UpdatedAt)
	if held {
		fmt.Fprintf(w, "driver: RUNNING (%s)\n", note)
	} else {
		fmt.Fprintf(w, "driver: not running (last: %s)\n", note)
	}
	if _, err := os.Stat(out + ".stop"); err == nil {
		fmt.Fprintf(w, "stop file present: %s.stop (no new cells will start)\n", out)
	}
	if pk := f.PlanKeyInfo; pk != nil {
		fmt.Fprintf(w, "engine %v tree %v dirty=%v profile=%v budget=%v llm=%v model=%v parallel=%v\n",
			short(fmt.Sprint(pk["engine_commit"])), short(fmt.Sprint(pk["engine_tree"])), pk["engine_dirty"], pk["profile"], pk["budget_runs"], pk["agent_llm"], pk["model"], pk["parallel"])
	}
	engineTree := ""
	if f.PlanKeyInfo != nil {
		engineTree = fmt.Sprint(f.PlanKeyInfo["engine_tree"])
	}
	latest := map[CellSpec]CellResult{}
	for _, c := range f.Cells {
		latest[CellSpec{c.Target, c.Method, c.Seed}] = c
	}
	skipped := map[CellSpec]string{}
	for _, s := range f.Skipped {
		skipped[s.CellSpec] = s.Reason
	}
	running := map[CellSpec]InProgress{}
	for _, p := range f.InProgress {
		running[p.CellSpec] = p
	}
	var done, stale, errs, tout, pend, run, skip int
	var walls []float64
	for _, p := range f.Plan {
		c, ok := latest[p]
		switch {
		case running[p].Target != "" && held:
			run++
		case ok && c.Finished() && (engineTree == "" || c.EngineTree == engineTree):
			done++
			if c.Status == "timeout" {
				tout++
			}
			walls = append(walls, c.WallS)
		case ok && c.Finished():
			stale++
		case skipped[p] != "":
			skip++
		case ok && c.Status == "error":
			errs++
		default:
			pend++
		}
	}
	fmt.Fprintf(w, "plan %d cells: done %d (timeouts %d), running %d, pending %d, errored %d (retried next launch), skipped %d, stale-engine %d\n",
		len(f.Plan), done, tout, run, pend, errs, skip, stale)
	if len(walls) > 0 {
		sort.Float64s(walls)
		med := walls[len(walls)/2]
		par := 1.0
		if f.PlanKeyInfo != nil {
			if v, ok := f.PlanKeyInfo["parallel"].(float64); ok && v > 0 {
				par = v
			}
		}
		left := float64(pend+run+errs+stale) * med / par
		fmt.Fprintf(w, "median cell wall %.0f s; rough time left %.1f h at parallel %.0f\n", med, left/3600, par)
	}
	// Per method summary over finished cells in plan.
	type agg struct{ n, found, fp, bugs, mech, mechN int }
	per := map[string]*agg{}
	for _, p := range f.Plan {
		c, ok := latest[p]
		if !ok || !c.Finished() {
			continue
		}
		a := per[c.Method]
		if a == nil {
			a = &agg{}
			per[c.Method] = a
		}
		a.n++
		a.fp += c.FalsePositives
		if c.Kind == "bug" {
			a.bugs++
			if c.Found {
				a.found++
			}
			if c.MechanismCorrect != nil {
				a.mechN++
				if *c.MechanismCorrect {
					a.mech++
				}
			}
		}
	}
	ms := make([]string, 0, len(per))
	for m := range per {
		ms = append(ms, m)
	}
	sort.Strings(ms)
	for _, m := range ms {
		a := per[m]
		fmt.Fprintf(w, "  %-13s cells %2d  found %d/%d bug cells  mechanism %d/%d  control false positives %d\n", m, a.n, a.found, a.bugs, a.mech, a.mechN, a.fp)
	}
	for _, p := range f.InProgress {
		if held {
			st, _ := time.Parse(time.RFC3339, p.StartedAt)
			fmt.Fprintf(w, "  running %s slot %s for %s (%s)\n", p.CellSpec, p.Slot, time.Since(st).Round(time.Second), p.RunsDir)
		}
	}
	n := 0
	for i := len(f.Cells) - 1; i >= 0 && n < 8; i-- {
		c := f.Cells[i]
		fmt.Fprintf(w, "  last %s %s finding=%s found=%v fp=%d runs=%d wall=%.0fs %s\n", CellSpec{c.Target, c.Method, c.Seed}, c.Status, c.FindingStatus, c.Found, c.FalsePositives, c.RunsUsed, c.WallS, c.FinishedAt)
		n++
	}
	if len(f.Skipped) > 0 {
		fmt.Fprintf(w, "skipped by gate:\n")
		for _, s := range f.Skipped {
			fmt.Fprintf(w, "  %s: %s\n", s.CellSpec, s.Reason)
		}
	}
	return nil
}

// ParseGroups expands "targets|methods|seeds" groups into cells. targets may
// be "all" (every dir under targetsRoot with target.yaml and truth.yaml) or
// "controls" / "bugs". Order: group, seed, target, method, so partial results
// stay balanced across methods.
func ParseGroups(groups []string, targetsRoot string) ([]CellSpec, error) {
	var out []CellSpec
	seen := map[CellSpec]bool{}
	for _, g := range groups {
		parts := strings.Split(g, "|")
		if len(parts) != 3 {
			return nil, fmt.Errorf("group %q: want targets|methods|seeds", g)
		}
		targets, err := expandTargets(strings.TrimSpace(parts[0]), targetsRoot)
		if err != nil {
			return nil, err
		}
		methods := splitList(parts[1])
		var seeds []int
		for _, s := range splitList(parts[2]) {
			n, err := strconv.Atoi(s)
			if err != nil {
				return nil, fmt.Errorf("group %q: seed %q", g, s)
			}
			seeds = append(seeds, n)
		}
		for _, m := range methods {
			switch m {
			case "random", "sweep", "single_agent", "team", "extractor":
			default:
				return nil, fmt.Errorf("unknown method %q", m)
			}
		}
		for _, s := range seeds {
			for _, t := range targets {
				for _, m := range methods {
					c := CellSpec{t, m, s}
					if !seen[c] {
						seen[c] = true
						out = append(out, c)
					}
				}
			}
		}
	}
	return out, nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func expandTargets(spec, root string) ([]string, error) {
	switch spec {
	case "all", "controls", "bugs":
	default:
		return splitList(spec), nil
	}
	ents, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var ctl, bug []string
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		if _, err := os.Stat(filepath.Join(dir, "target.yaml")); err != nil {
			continue
		}
		ak, err := LoadAnswerKey(dir)
		if err != nil {
			continue // no answer key: not a bench target
		}
		if ak.Kind == "control" {
			ctl = append(ctl, e.Name())
		} else {
			bug = append(bug, e.Name())
		}
	}
	switch spec {
	case "controls":
		return ctl, nil
	case "bugs":
		return bug, nil
	}
	return append(ctl, bug...), nil
}

func cfg0(m string) string {
	if m == "" {
		return "engine default model"
	}
	return m
}
