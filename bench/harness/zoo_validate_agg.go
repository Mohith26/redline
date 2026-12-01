// zoo_validate_agg.go: per-target result files and the aggregate.
//
// The validator writes one file per target, results/zoo_validation/<t>.json
// (ZooTargetDoc: the full run record of that target plus the exact harness
// commit, command, profile and thresholds that produced it). AggregateZoo
// rebuilds results/zoo_validation.json (ZooAggDoc) from those files only, so
// workers that validate disjoint targets never write the same file. The
// aggregate is "complete" only when all 15 zoo targets have a finished file
// that passes.
//
// Two per-target formats exist on main, and the aggregate reads both:
//   - ZooTargetDoc (written with --out-dir): {"target", "status", "pass", "result": ZooResult, ...}
//   - a run file (written with --out for a single target): {"status", "redline_commit",
//     "command", "targets": [ZooResult], "status_note"}; its file-level status
//     ("partial") describes the 15-target run, so the target counts as finished
//     when its ZooResult has finished_at.
//   - a not-run stub: {"name", "status": "NOT_RUN", "status_note"}.
//
// Rebuild the aggregate without Docker:
//
//	go test -tags=zoovalidate -run TestZooAggregate ./bench/harness/
package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Mohith26/redline/internal/judge"
)

// ZooTargets is the 15-target zoo (12 bug targets + 3 controls).
var ZooTargets = []string{
	"mailgate", "retrystorm", "stampede", "poolhog", "unboundq", "sinkhole",
	"coldstart", "timeoutcascade", "gcspiral", "liarhealth", "fanout", "herdlock",
	"clean-go", "clean-node", "clean-py",
}

// HarnessPaths are the paths whose last commit identifies the harness that
// produced a result (validator, generator, LB, judge, levers).
var HarnessPaths = []string{"bench/harness", "cmd/rl-load", "cmd/rl-lb", "internal/judge", "internal/levers"}

// MethodNote describes how every validation run is produced.
const MethodNote = "Fleet per spec 7.2: entry service x target.yaml replicas behind rl-lb (least_conn, 5 s per-try upstream timeout, retry-on-next-upstream 1 which fires on transport errors only because a timed-out client cancels the proxied request, active /healthz checks every 1 s, passive ejection off, mem_limit 512m; rl-lb image redline-rl-lb:zoo built from cmd/rl-lb unmodified, which shares one upstream Transport and answers 502 on upstream transport errors), dependencies once each. Fresh fleet per repeat (compose down -v, up --force-recreate). rl-load (linux build of cmd/rl-load) runs as a container (4 CPUs, GOMAXPROCS=4 so the Go runtime is never CFS-throttled) on the fleet network and targets rl-lb directly, so Docker Desktop's host port forwarder is not in the measured path; its control endpoint is published on 127.0.0.1 for rate changes, and the run clock starts when that endpoint first answers. Protocol per spec 8.1, fast profile (x0.4): warmup 12 s, baseline 12 s at 1.0x, vulnerable 12 s, trigger T = truth duration_s, recovery W = max(24, 1.6T), and on trigger runs a hysteresis probe (12 s at 0.5x, 24 s back at L). Levers via internal/levers (L2 docker pause/kill of the last N entry replicas, L3 docker update cpus+cpuset, L8 redis FLUSHALL via docker exec, L9 parallel docker restart, L12 rl-lb POST /config) applied at the start of the trigger window and reverted at its end; L11 client retry is the rl-load retry/backoff/timeout flags; L1 via the rl-load control endpoint. Load: a load-only trigger is a surge during T; otherwise the trigger's load is L, held from the vulnerable window through recovery, and the control run uses the same L and env levers with trigger levers off. Verdicts from internal/judge.Classify with judge.DefaultThresholds() unchanged. Each arm runs until it has `repeats` conclusive runs (max repeats+max_extra attempts); an INCONCLUSIVE run (judge: offered-weighted mean generator lag over the run > 2% or baseline CV > 0.05, i.e. the run could not be measured) is recorded in *_attempts with its cause in inconclusive_cause and replaced with the next seed; it never counts toward pass or fail."

// ControlTriggerRule documents --control-triggers=dominant.
const ControlTriggerRule = "control-triggers=dominant: every non-load-only known trigger, plus the dominant load-only trigger (highest surge, then longest, then most retries); a STABLE control never times out, so retry settings of the dominated load-only triggers never fire"

// ZooTargetDoc is results/zoo_validation/<target>.json.
type ZooTargetDoc struct {
	Target          string           `json:"target"`
	Status          string           `json:"status"` // in_progress | finished
	Pass            bool             `json:"pass"`
	UpdatedAt       string           `json:"updated_at"`
	RedlineCommit   string           `json:"redline_commit"`
	HarnessCommit   string           `json:"harness_commit"`
	TargetCommit    string           `json:"target_commit"`
	DirtyPaths      []string         `json:"dirty_paths,omitempty"` // uncommitted harness/target changes at run start
	Command         string           `json:"command"`
	HostLoadAtStart string           `json:"host_load_at_start,omitempty"`
	Profile         Profile          `json:"profile"`
	JudgeThresholds judge.Thresholds `json:"judge_thresholds"`
	Repeats         int              `json:"repeats"`
	MaxExtra        int              `json:"max_extra"`
	Method          string           `json:"method"`
	ControlTrigRule string           `json:"control_trigger_rule,omitempty"`
	ControlTriggers []ZooKnown       `json:"control_triggers_run,omitempty"`
	Result          ZooResult        `json:"result"`
}

// ZooAggEntry is one target's line in the aggregate.
type ZooAggEntry struct {
	Target             string   `json:"target"`
	Name               string   `json:"name"` // = Target; read by ValidationGate
	Kind               string   `json:"kind"`
	State              string   `json:"state"` // PASS | FAIL | IN_PROGRESS | NOT_RUN | MISSING
	Pass               bool     `json:"pass"`  // State == PASS; read by ValidationGate
	TriggerMatched     int      `json:"trigger_matched_count"`
	BaselineStable     int      `json:"baseline_stable_count"`
	File               string   `json:"file"`
	Format             string   `json:"format,omitempty"` // target_doc | run_file | not_run
	Note               string   `json:"note,omitempty"`   // status_note of a run file or stub
	RedlineCommit      string   `json:"redline_commit,omitempty"`
	HarnessCommit      string   `json:"harness_commit,omitempty"`
	TargetCommit       string   `json:"target_commit,omitempty"`
	ExpectedVerdict    string   `json:"expected_verdict,omitempty"`
	AcceptedVerdicts   []string `json:"accepted_verdicts,omitempty"`
	BaselineRPS        float64  `json:"baseline_rps,omitempty"`
	Replicas           int      `json:"replicas,omitempty"`
	BaselineVerdicts   []string `json:"baseline_verdicts,omitempty"`
	BaselineAttempts   []string `json:"baseline_attempts,omitempty"`
	TriggerVerdicts    []string `json:"trigger_verdicts,omitempty"`
	TriggerAttempts    []string `json:"trigger_attempts,omitempty"`
	ControlTriggers    []string `json:"control_triggers,omitempty"` // "<from>: <verdicts> (attempts ...)"
	InconclusiveCauses []string `json:"inconclusive_causes,omitempty"`
	FinishedAt         string   `json:"finished_at,omitempty"`
}

// ZooAggDoc is results/zoo_validation.json.
type ZooAggDoc struct {
	Status          string            `json:"status"` // complete | partial
	UpdatedAt       string            `json:"updated_at"`
	Rule            string            `json:"rule"`
	Source          string            `json:"source"`
	HarnessCommits  []string          `json:"harness_commits"`
	JudgeThresholds judge.Thresholds  `json:"judge_thresholds"`
	Profile         Profile           `json:"profile"`
	Method          string            `json:"method"`
	Summary         map[string]string `json:"summary"`
	Totals          map[string]int    `json:"totals"`
	Targets         []ZooAggEntry     `json:"targets"`
}

// TargetDocPath is <dir>/<target>.json.
func TargetDocPath(dir, target string) string { return filepath.Join(dir, target+".json") }

// WriteTargetDoc writes one per-target file atomically.
func WriteTargetDoc(dir string, d ZooTargetDoc) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	p := TargetDocPath(dir, d.Target)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// ReadTargetDoc reads one per-target file.
func ReadTargetDoc(dir, target string) (ZooTargetDoc, error) {
	var d ZooTargetDoc
	b, err := os.ReadFile(TargetDocPath(dir, target))
	if err != nil {
		return d, err
	}
	err = json.Unmarshal(b, &d)
	return d, err
}

// zooRunFile is the run-file and not-run-stub shape (see the file comment).
type zooRunFile struct {
	Name          string      `json:"name"`
	Status        string      `json:"status"`
	StatusNote    string      `json:"status_note"`
	RedlineCommit string      `json:"redline_commit"`
	Targets       []ZooResult `json:"targets"`
}

// readAnyTargetDoc reads <dir>/<target>.json in any of the three formats.
// It returns a ZooTargetDoc (for a run file: Status "finished" when the
// target's result has finished_at, Pass from the result), the format name,
// and the file's status_note. ok is false when the file is absent or holds
// no entry for target.
func readAnyTargetDoc(dir, target string) (d ZooTargetDoc, format, note string, ok bool) {
	b, err := os.ReadFile(TargetDocPath(dir, target))
	if err != nil {
		return d, "", "", false
	}
	if json.Unmarshal(b, &d) == nil && d.Target == target {
		return d, "target_doc", "", true
	}
	var rf zooRunFile
	if err := json.Unmarshal(b, &rf); err != nil {
		return ZooTargetDoc{}, "", "", false
	}
	for _, r := range rf.Targets {
		if r.Name != target {
			continue
		}
		st := "in_progress"
		if r.FinishedAt != "" {
			st = "finished"
		}
		return ZooTargetDoc{Target: target, Status: st, Pass: r.Pass, RedlineCommit: rf.RedlineCommit, Result: r}, "run_file", rf.StatusNote, true
	}
	if rf.Name == target && strings.EqualFold(rf.Status, "NOT_RUN") {
		return ZooTargetDoc{Target: target, Status: "not_run"}, "not_run", rf.StatusNote, true
	}
	return ZooTargetDoc{}, "", "", false
}

// AggregateZoo builds the aggregate from the per-target files in dir.
// relDir is how dir is named inside the aggregate (e.g. results/zoo_validation).
func AggregateZoo(dir, relDir string) ZooAggDoc {
	agg := ZooAggDoc{
		UpdatedAt:       time.Now().UTC().Format(time.RFC3339),
		Rule:            "Spec 14.1: every bug target's known trigger gives an accepted verdict in 3 of 3 conclusive runs and its baseline is STABLE in 3 of 3; every control is STABLE 3 of 3 at baseline and under every applicable known trigger (" + ControlTriggerRule + "). status is complete only when all 15 targets have a finished per-target file that passes.",
		Source:          relDir + "/<target>.json (one file per target; this file is rebuilt from them by AggregateZoo)",
		JudgeThresholds: judge.DefaultThresholds(),
		Profile:         FastProfile(),
		Method:          MethodNote,
		Summary:         map[string]string{},
		Totals:          map[string]int{},
	}
	commits := map[string]bool{}
	for _, n := range ZooTargets {
		e := ZooAggEntry{Target: n, Name: n, File: relDir + "/" + n + ".json", State: "MISSING"}
		d, format, note, ok := readAnyTargetDoc(dir, n)
		if ok && format == "not_run" {
			e.State, e.Format, e.Note = "NOT_RUN", format, note
		} else if ok {
			r := d.Result
			e.Format, e.Note, e.RedlineCommit = format, note, d.RedlineCommit
			e.TriggerMatched, e.BaselineStable = r.TriggerMatched, r.BaselineStable
			e.Kind, e.HarnessCommit, e.TargetCommit = r.Kind, d.HarnessCommit, d.TargetCommit
			e.ExpectedVerdict, e.AcceptedVerdicts = r.ExpectedVerdict, r.AcceptedVerdicts
			e.BaselineRPS, e.Replicas = r.BaselineRPS, r.Replicas
			e.BaselineVerdicts, e.BaselineAttempts = r.BaselineVerdicts, r.BaselineAttempts
			e.TriggerVerdicts, e.TriggerAttempts = r.TriggerVerdicts, r.TriggerAttempts
			e.FinishedAt = r.FinishedAt
			for _, ts := range r.ControlTriggers {
				e.ControlTriggers = append(e.ControlTriggers, fmt.Sprintf("%s: %v (attempts %v)", ts.From, ts.Verdicts, ts.Attempts))
			}
			e.InconclusiveCauses = InconclusiveCauses(r)
			switch {
			case d.Status != "finished" || r.FinishedAt == "":
				e.State = "IN_PROGRESS"
			case d.Pass:
				e.State, e.Pass = "PASS", true
			default:
				e.State = "FAIL"
			}
			if d.HarnessCommit != "" {
				commits[d.HarnessCommit] = true
			}
		}
		agg.Totals[e.State]++
		agg.Summary[n] = fmt.Sprintf("%s baseline=%v trigger=%v (attempts: baseline=%v trigger=%v)", e.State, e.BaselineVerdicts, e.TriggerVerdicts, e.BaselineAttempts, e.TriggerAttempts)
		if len(e.ControlTriggers) > 0 {
			agg.Summary[n] += " controls: " + strings.Join(e.ControlTriggers, "; ")
		}
		if e.Note != "" {
			agg.Summary[n] += " note: " + e.Note
		}
		agg.Targets = append(agg.Targets, e)
	}
	for c := range commits {
		agg.HarnessCommits = append(agg.HarnessCommits, c)
	}
	sort.Strings(agg.HarnessCommits)
	agg.Status = "partial"
	if agg.Totals["PASS"] == len(ZooTargets) {
		agg.Status = "complete"
	}
	agg.Summary["_totals"] = fmt.Sprintf("%d of %d targets pass (%d fail, %d in progress, %d not run, %d missing)",
		agg.Totals["PASS"], len(ZooTargets), agg.Totals["FAIL"], agg.Totals["IN_PROGRESS"], agg.Totals["NOT_RUN"], agg.Totals["MISSING"])
	return agg
}

// WriteAggregate rebuilds outPath from the per-target files in dir.
func WriteAggregate(dir, relDir, outPath string) (ZooAggDoc, error) {
	agg := AggregateZoo(dir, relDir)
	b, err := json.MarshalIndent(agg, "", "  ")
	if err != nil {
		return agg, err
	}
	tmp := outPath + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return agg, err
	}
	return agg, os.Rename(tmp, outPath)
}

// InconclusiveCauses lists "<arm> seed <s>: <cause>" for every INCONCLUSIVE run.
func InconclusiveCauses(r ZooResult) []string {
	var out []string
	add := func(arm string, runs []RunRecord) {
		for _, x := range runs {
			if x.Verdict == string(judge.Inconclusive) {
				out = append(out, fmt.Sprintf("%s seed %d: %s", arm, x.Seed, x.InconclusiveCause))
			}
		}
	}
	add("baseline", r.BaselineRuns)
	add("trigger", r.TriggerRuns)
	for _, ts := range r.ControlTriggers {
		add("control/"+ts.From, ts.Runs)
	}
	return out
}

// InconclusiveCause names the Section 8.2 gate(s) that fired, with values.
func InconclusiveCause(m judge.Metrics, th judge.Thresholds, reason string) string {
	var parts []string
	if m.GeneratorLagMean > th.GeneratorLagMax {
		parts = append(parts, fmt.Sprintf("generator lag: mean %.4f > %.2f (worst tick %.3f)", m.GeneratorLagMean, th.GeneratorLagMax, m.GeneratorLagMax))
	}
	if m.BaselineCV > th.BaselineCVMax {
		parts = append(parts, fmt.Sprintf("baseline CV: %.4f > %.2f (baseline median goodput %.3f)", m.BaselineCV, th.BaselineCVMax, m.G0))
	}
	if len(parts) == 0 {
		return reason
	}
	return strings.Join(parts, "; ")
}

// Provenance returns the HEAD commit, the last commit touching the harness
// paths, the last commit touching the target dir, and any uncommitted
// changes under those paths.
func Provenance(root, targetDir string) (head, harness, target string, dirty []string) {
	git := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", root}, args...)...).Output()
		if err != nil {
			return "unknown"
		}
		return strings.TrimSpace(string(out))
	}
	head = git("rev-parse", "HEAD")
	harness = git(append([]string{"log", "-1", "--format=%H", "--"}, HarnessPaths...)...)
	rel, err := filepath.Rel(root, targetDir)
	if err != nil {
		rel = targetDir
	}
	target = git("log", "-1", "--format=%H", "--", rel)
	st := git(append([]string{"status", "--porcelain", "--"}, append(append([]string{}, HarnessPaths...), rel)...)...)
	for _, l := range strings.Split(st, "\n") {
		if l = strings.TrimSpace(l); l != "" && l != "unknown" {
			dirty = append(dirty, l)
		}
	}
	return
}

// HostLoad returns the host load averages (best effort).
func HostLoad() string {
	out, err := exec.Command("uptime").Output()
	if err != nil {
		return ""
	}
	s := strings.TrimSpace(string(out))
	if i := strings.Index(s, "load average"); i >= 0 {
		s = s[i:]
	}
	return s
}
