//go:build integration

// S5 with real processes (Section 10): run `redline run` once uninterrupted,
// then again with the redline process tree SIGKILLed at several step
// boundaries and mid-step, resuming each time with --resume <inv> after the
// lease expires. The final state, the per-hypothesis decisions, and the
// confirmed finding must match the uninterrupted run.
//
// The target is given by path, never by name:
//
//	REDLINE_S5_TARGET=/abs/path/to/target \
//	REDLINE_S5_ARGS="--method sweep --llm none --detect-only --budget runs=6" \
//	REDLINE_S5_OUT=/abs/path/results/S5_process.json \
//	go test -tags integration -run TestS5ProcessKillResume -timeout 120m ./cmd/redline/
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type s5Kill struct {
	Label   string        `json:"label"`
	Pattern string        `json:"pattern"`
	Delay   time.Duration `json:"-"`
	DelayS  float64       `json:"delay_s"`
	Nth     int           `json:"nth"` // kill on the nth match in this process (1-based)
}

type s5Segment struct {
	Process    int     `json:"process"`
	Args       string  `json:"args"`
	KillLabel  string  `json:"kill_label,omitempty"`
	Killed     bool    `json:"killed"`
	LastLine   string  `json:"last_line_before_kill,omitempty"`
	WallS      float64 `json:"wall_s"`
	ExitStatus string  `json:"exit_status"`
}

type s5Run struct {
	InvestigationID string            `json:"investigation_id"`
	FinalState      string            `json:"final_state"`
	Status          string            `json:"status"`
	Finding         string            `json:"finding_hypothesis"`
	Decisions       map[string]string `json:"decisions"`
	TrialVerdicts   []string          `json:"trial_verdicts"`
	Resumes         int               `json:"resumes"`
	Segments        []s5Segment       `json:"segments"`
	WallS           float64           `json:"wall_s"`
}

var invLineRE = regexp.MustCompile(`redline: investigation=(\S+)`)
var finalLineRE = regexp.MustCompile(`redline: final state=(\S+)`)

// startRedline starts bin args in its own process group and streams its
// output to logPath and to a line channel.
func startRedline(t *testing.T, bin, dir, logPath string, args []string) (*exec.Cmd, <-chan string, *sync.WaitGroup) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw
	lf, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 4096)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer lf.Close()
		defer close(lines)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			l := sc.Text()
			fmt.Fprintln(lf, l)
			lines <- l
		}
	}()
	go func() {
		cmd.Wait()
		pw.Close()
	}()
	return cmd, lines, &wg
}

// runSegment runs one redline process. With kill != nil, it SIGKILLs the
// process group kill.Delay after the kill.Nth line matching kill.Pattern.
func runSegment(t *testing.T, bin, dir, logPath string, args []string, kill *s5Kill, limit time.Duration) (seg s5Segment, inv, final string) {
	t0 := time.Now()
	cmd, lines, wg := startRedline(t, bin, dir, logPath, args)
	seg.Args = strings.Join(args, " ")
	var killAt <-chan time.Time
	matches := 0
	var re *regexp.Regexp
	if kill != nil {
		re = regexp.MustCompile(kill.Pattern)
		seg.KillLabel = kill.Label
	}
	deadline := time.After(limit)
	last := ""
loop:
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				break loop
			}
			last = l
			if m := invLineRE.FindStringSubmatch(l); m != nil {
				inv = m[1]
			}
			if m := finalLineRE.FindStringSubmatch(l); m != nil {
				final = m[1]
			}
			if re != nil && killAt == nil && re.MatchString(l) {
				matches++
				if matches >= kill.Nth {
					killAt = time.After(kill.Delay)
				}
			}
		case <-killAt:
			seg.Killed = true
			seg.LastLine = last
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			killAt = nil
		case <-deadline:
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			t.Errorf("segment exceeded %s", limit)
			break loop
		}
	}
	wg.Wait()
	for cmd.ProcessState == nil {
		time.Sleep(50 * time.Millisecond)
	}
	seg.ExitStatus = cmd.ProcessState.String()
	seg.WallS = time.Since(t0).Seconds()
	return seg, inv, final
}

func readS5Summary(t *testing.T, runDir string) (status, finding string, decisions map[string]string, verdicts []string, resumes int) {
	b, err := os.ReadFile(filepath.Join(runDir, "summary.json"))
	if err != nil {
		logs, _ := filepath.Glob(filepath.Join(filepath.Dir(filepath.Dir(runDir)), "*.log"))
		for _, l := range logs {
			lb, _ := os.ReadFile(l)
			ls := string(lb)
			if len(ls) > 3000 {
				ls = ls[len(ls)-3000:]
			}
			t.Logf("tail of %s:\n%s", l, ls)
		}
		t.Fatalf("summary: %v", err)
	}
	var s struct {
		Status  string `json:"status"`
		Finding *struct {
			ID string `json:"id"`
		} `json:"finding_hypothesis"`
		Outcomes []struct {
			ID     string `json:"hypothesis_id"`
			Status string `json:"status"`
		} `json:"outcomes"`
		Trials []struct {
			Kind    string `json:"kind"`
			HypID   string `json:"hypothesis_id"`
			Verdict string `json:"verdict"`
		} `json:"trials"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	decisions = map[string]string{}
	for _, o := range s.Outcomes {
		decisions[o.ID] = o.Status
	}
	for _, tr := range s.Trials {
		verdicts = append(verdicts, tr.Kind+":"+tr.HypID+":"+tr.Verdict)
	}
	if s.Finding != nil {
		finding = s.Finding.ID
	}
	if eb, err := os.ReadFile(filepath.Join(runDir, "engine_state.json")); err == nil {
		var es struct {
			Resumes int `json:"resumes"`
		}
		json.Unmarshal(eb, &es)
		resumes = es.Resumes
	}
	return s.Status, finding, decisions, verdicts, resumes
}

func TestS5ProcessKillResume(t *testing.T) {
	target := os.Getenv("REDLINE_S5_TARGET")
	if target == "" {
		t.Skip("set REDLINE_S5_TARGET to a target directory")
	}
	extra := strings.Fields(os.Getenv("REDLINE_S5_ARGS"))
	if len(extra) == 0 {
		extra = strings.Fields("--method sweep --llm none --detect-only --budget runs=6")
	}
	repo, _ := filepath.Abs("../..")
	binDir := t.TempDir()
	for _, b := range []string{"redline", "rl-load"} {
		c := exec.Command("go", "build", "-o", filepath.Join(binDir, b), "./cmd/"+b)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", b, err, out)
		}
	}
	bin := filepath.Join(binDir, "redline")
	work := os.Getenv("REDLINE_S5_WORK")
	if work == "" {
		work = t.TempDir()
	}
	os.MkdirAll(work, 0o755)
	base := append([]string{"run", target, "--profile", "fast", "--seed", "1", "--deadline", "40m"}, extra...)

	// Uninterrupted reference run.
	refDir := filepath.Join(work, "ref")
	t0 := time.Now()
	seg, refInv, refFinal := runSegment(t, bin, repo, filepath.Join(work, "ref.log"), append(append([]string{}, base...), "--runs-dir", refDir), nil, 45*time.Minute)
	ref := s5Run{InvestigationID: refInv, FinalState: refFinal, Segments: []s5Segment{seg}, WallS: time.Since(t0).Seconds()}
	if refInv == "" {
		t.Fatal("reference run printed no investigation id")
	}
	ref.Status, ref.Finding, ref.Decisions, ref.TrialVerdicts, ref.Resumes = readS5Summary(t, filepath.Join(refDir, refInv))

	// Killed and resumed run.
	kills := []s5Kill{
		{Label: "mid BUILD", Pattern: `^\[BUILD\]`, Delay: 3 * time.Second, Nth: 1},
		{Label: "mid BASELINE trial", Pattern: `^\[BASELINE\] baseline trial`, Delay: 12 * time.Second, Nth: 1},
		{Label: "BASELINE to MAP boundary", Pattern: `^\[BASELINE\] verdict=`, Delay: 0, Nth: 1},
		{Label: "mid first TEST trial", Pattern: `^\[TEST\] method=`, Delay: 20 * time.Second, Nth: 1},
		{Label: "between TEST trials", Pattern: `^\[RUN \d+\]`, Delay: 500 * time.Millisecond, Nth: 1},
		{Label: "mid later TEST trial", Pattern: `^\[RUN \d+\]`, Delay: 15 * time.Second, Nth: 1},
	}
	for i := range kills {
		kills[i].DelayS = kills[i].Delay.Seconds()
	}
	killDir := filepath.Join(work, "kill")
	t1 := time.Now()
	run := s5Run{}
	args := append(append([]string{}, base...), "--runs-dir", killDir)
	for i := 0; ; i++ {
		var k *s5Kill
		if i < len(kills) {
			k = &kills[i]
		}
		segArgs := args
		if run.InvestigationID != "" {
			segArgs = []string{"run", target, "--resume", run.InvestigationID, "--runs-dir", killDir, "--deadline", "40m"}
		}
		seg, inv, final := runSegment(t, bin, repo, filepath.Join(work, fmt.Sprintf("kill-%d.log", i)), segArgs, k, 45*time.Minute)
		seg.Process = i + 1
		run.Segments = append(run.Segments, seg)
		if run.InvestigationID == "" {
			run.InvestigationID = inv
		}
		if run.InvestigationID == "" {
			t.Fatal("killed run printed no investigation id")
		}
		if !seg.Killed {
			run.FinalState = final
			break
		}
		if i > len(kills)+3 {
			t.Fatal("too many segments")
		}
		// Let the dead holder's lease expire (LeaseTTL 15 s).
		time.Sleep(17 * time.Second)
	}
	run.WallS = time.Since(t1).Seconds()
	run.Status, run.Finding, run.Decisions, run.TrialVerdicts, run.Resumes = readS5Summary(t, filepath.Join(killDir, run.InvestigationID))

	killed := 0
	for _, s := range run.Segments {
		if s.Killed {
			killed++
		}
	}
	sameDecisions := len(ref.Decisions) == len(run.Decisions)
	for k, v := range ref.Decisions {
		if run.Decisions[k] != v {
			sameDecisions = false
		}
	}
	classes := func(vs []string) []string {
		out := append([]string{}, vs...)
		sort.Strings(out)
		return out
	}
	sameVerdicts := strings.Join(classes(ref.TrialVerdicts), ",") == strings.Join(classes(run.TrialVerdicts), ",")
	pass := ref.FinalState == run.FinalState && ref.Status == run.Status && ref.Finding == run.Finding && sameDecisions
	res := map[string]any{
		"study":                       "S5_process",
		"title":                       "Self-durability with real processes: SIGKILL of the redline process tree at step boundaries and mid-step, then --resume",
		"command":                     "REDLINE_S5_TARGET=" + target + " REDLINE_S5_ARGS=\"" + strings.Join(extra, " ") + "\" go test -tags integration -run TestS5ProcessKillResume -timeout 120m ./cmd/redline/",
		"redline_args":                strings.Join(base, " "),
		"kill_plan":                   kills,
		"kills_landed":                killed,
		"uninterrupted":               ref,
		"killed_and_resumed":          run,
		"same_final_state":            ref.FinalState == run.FinalState,
		"same_status":                 ref.Status == run.Status,
		"same_finding":                ref.Finding == run.Finding,
		"same_decisions":              sameDecisions,
		"same_trial_verdict_multiset": sameVerdicts,
		"pass":                        pass,
		"criterion":                   "final state, investigation status, confirmed finding hypothesis, and every hypothesis decision equal the uninterrupted run (Section 10). Trial verdict multisets are reported; a killed mid-trial run is repeated on resume, and timing metrics may differ within noise.",
		"ts":                          time.Now().Format(time.RFC3339),
	}
	if out := os.Getenv("REDLINE_S5_OUT"); out != "" {
		b, _ := json.MarshalIndent(res, "", "  ")
		if err := os.WriteFile(out, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	t.Logf("%s", b)
	if killed < 3 {
		t.Errorf("only %d kills landed", killed)
	}
	if !pass {
		t.Errorf("resumed run differs from the uninterrupted run")
	}
}
