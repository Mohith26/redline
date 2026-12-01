package harness

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeRedline is a stand-in `redline run` that writes a summary.json (and a
// finding when FAKE_CONFIRM=1) into <runs-dir>/<inv>/, like the engine does.
const fakeRedline = `#!/bin/bash
runs=""; method=""; seed=""
while [ $# -gt 0 ]; do
  case "$1" in
    --runs-dir) runs="$2"; shift;;
    --method) method="$2"; shift;;
    --seed) seed="$2"; shift;;
  esac
  shift
done
inv="inv_fake_${method}_${seed}"
mkdir -p "$runs/$inv"
echo "redline: investigation=$inv target=x profile=fast llm=none"
if [ -f "$FAKE_DIR/fail_$method" ]; then echo boom >&2; rm -f "$FAKE_DIR/fail_$method"; exit 3; fi
st=NO_FINDING; hyp=null; fp=""
if [ "$method" = "team" ]; then
  st=CONFIRMED
  hyp='{"class":"lock_contention_core_scaling","evidence":[{"file":"src/gateway/main.go","line":50}]}'
  fp="$runs/$inv/finding-x.json"
  echo '{"confirmations":[{"verdict_class":"METASTABLE_STUCK"}]}' > "$fp"
fi
cat > "$runs/$inv/summary.json" <<EOF
{"investigation_id":"$inv","status":"$st","finding_hypothesis":$hyp,"llm_calls":7,"llm_tokens":1234,
 "test_runs_used":6,"runs_to_first_confirmation":4,"total_trials":6,
 "trials":[{"verdict":"STABLE"},{"verdict":"METASTABLE_STUCK"}],"finding_path":"$fp","model":"m"}
EOF
echo "$method" >> "$FAKE_DIR/calls"
`

func setupFakeRepo(t *testing.T) (repo, bin, fakeDir string) {
	t.Helper()
	repo = t.TempDir()
	run := func(args ...string) {
		c := exec.Command("git", args...)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("init", "-q")
	must := func(p, s string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	must("cmd/redline/main.go", "package main\n")
	must("bench/targets/bugsvc/target.yaml", "name: bugsvc\nentry: api\nport: 8080\n")
	must("bench/targets/bugsvc/truth.yaml", "name: bugsvc\nbug_class: lock_contention_core_scaling\nlocation:\n  file: src/gateway/main.go\n  line_start: 45\n  line_end: 76\nexpected_verdict: METASTABLE\n")
	must("bench/targets/ctl/target.yaml", "name: ctl\nentry: api\nport: 8080\n")
	must("bench/targets/ctl/truth.yaml", "name: ctl\nkind: control\nbug_class: none\nexpected_verdict: STABLE\n")
	fakeDir = t.TempDir()
	bin = filepath.Join(fakeDir, "redline")
	if err := os.WriteFile(bin, []byte(fakeRedline), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_DIR", fakeDir)
	return
}

func TestRunBenchResumeScoreAndStatus(t *testing.T) {
	repo, bin, fakeDir := setupFakeRepo(t)
	out := filepath.Join(repo, "results", "S1.json")
	cells, err := ParseGroups([]string{"all|random,team|1", "bugsvc|team|2"}, filepath.Join(repo, "bench/targets"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cells) != 5 || cells[0].Target != "ctl" {
		t.Fatalf("cells %+v (controls must come first)", cells)
	}
	// Slot script stub that records acquire/release.
	slot := filepath.Join(fakeDir, "slot.sh")
	os.WriteFile(slot, []byte("#!/bin/bash\necho \"$1 $2\" >> \"$FAKE_DIR/slots\"\n[ \"$1\" = acquire ] && echo 3\nexit 0\n"), 0o755)
	os.WriteFile(filepath.Join(fakeDir, "fail_random"), []byte("x"), 0o644)
	cfg := BenchConfig{RepoRoot: repo, TargetsRoot: filepath.Join(repo, "bench/targets"), Out: out,
		RunsRoot: filepath.Join(repo, "runs"), Cells: cells, Parallel: 2, SlotScript: slot, CellTimeout: time.Minute,
		Binary: bin, NoDocker: true, AgentLLM: "ollama", Model: "m"}
	if err := RunBench(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	f, err := LoadBenchFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Cells) != 5 {
		t.Fatalf("cells %d", len(f.Cells))
	}
	var errored int
	for _, c := range f.Cells {
		if c.InvestigationID == "" || c.EngineTree == "" || c.TargetTree == "" || c.Slot != "3" {
			t.Fatalf("missing provenance: %+v", c)
		}
		switch {
		case c.Status == "error":
			errored++
		case c.Target == "bugsvc" && c.Method == "team":
			if !c.Found || c.MechanismCorrect == nil || !*c.MechanismCorrect || c.RunsToFirstConf == nil || *c.RunsToFirstConf != 4 || c.Tokens != 1234 {
				t.Fatalf("bug team cell scored wrong: %+v", c)
			}
		case c.Target == "ctl" && c.Method == "team":
			if c.FalsePositives != 1 || c.Found {
				t.Fatalf("control confirmed must be a false positive: %+v", c)
			}
		case c.Method == "random":
			if c.MechanismCorrect != nil || c.LLM != "none" || c.Model != "" {
				t.Fatalf("random has no mechanism and no model: %+v", c)
			}
		}
	}
	if errored != 1 {
		t.Fatalf("want exactly one errored cell (injected), got %d", errored)
	}
	slots, _ := os.ReadFile(filepath.Join(fakeDir, "slots"))
	if strings.Count(string(slots), "acquire") != 5 || strings.Count(string(slots), "release 3") != 5 {
		t.Fatalf("slot calls: %s", slots)
	}
	// Resume: only the errored cell runs again.
	os.Remove(filepath.Join(fakeDir, "calls"))
	if err := RunBench(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(filepath.Join(fakeDir, "calls"))
	if strings.TrimSpace(string(calls)) != "random" {
		t.Fatalf("resume reran %q, want only the errored random cell", calls)
	}
	f, _ = LoadBenchFile(out)
	if len(f.Cells) != 5 {
		t.Fatalf("after resume %d cells", len(f.Cells))
	}
	// A target change re-runs that target's cells and supersedes the old ones.
	os.WriteFile(filepath.Join(repo, "bench/targets/ctl/extra.txt"), []byte("changed"), 0o644)
	os.Remove(filepath.Join(fakeDir, "calls"))
	if err := RunBench(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	calls, _ = os.ReadFile(filepath.Join(fakeDir, "calls"))
	if n := len(strings.Fields(string(calls))); n != 2 {
		t.Fatalf("target change should rerun 2 ctl cells, ran %q", calls)
	}
	f, _ = LoadBenchFile(out)
	if len(f.Superseded) != 2 || len(f.Cells) != 5 {
		t.Fatalf("superseded %d cells %d", len(f.Superseded), len(f.Cells))
	}
	var buf bytes.Buffer
	if err := Status(out, &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "plan 5 cells: done 5") {
		t.Fatalf("status:\n%s", buf.String())
	}
}

func TestLockIsExclusive(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.lock")
	un, err := AcquireLock(p)
	if err != nil {
		t.Fatal(err)
	}
	if held, _ := LockHeld(p); !held {
		t.Fatal("lock not reported held")
	}
	un()
	if held, _ := LockHeld(p); held {
		t.Fatal("lock still held after release")
	}
}

func TestValidationGate(t *testing.T) {
	p := filepath.Join(t.TempDir(), "zv.json")
	os.WriteFile(p, []byte(`{"redline_commit":"abc","targets":[{"name":"a","pass":true,"trigger_matched_count":3,"baseline_stable_count":3},{"name":"b","pass":false}]}`), 0o644)
	g, err := ValidationGate(p)
	if err != nil {
		t.Fatal(err)
	}
	bug := AnswerKey{Kind: "bug"}
	if ok, _ := g("a", bug); !ok {
		t.Fatal("a should pass")
	}
	if ok, _ := g("b", bug); ok {
		t.Fatal("b should be gated")
	}
	if ok, _ := g("c", bug); ok {
		t.Fatal("c has no entry and should be gated")
	}
	if ok, _ := g("c", AnswerKey{Kind: "control"}); !ok {
		t.Fatal("controls are not gated")
	}
}

func TestAnswerKeyLocationsAndScore(t *testing.T) {
	src := "bug_class: retry_timeout\nlocation:\n  files:\n    - {file: src/edge/main.go, line_start: 28, line_end: 43}\n    - {file: src/api/main.go,  line_start: 25, line_end: 40}\nexpected_verdict: METASTABLE\n"
	locs := parseTruthLocations(src)
	if len(locs) != 2 || locs[1].File != "src/api/main.go" || locs[1].LineEnd != 40 {
		t.Fatalf("locs %+v", locs)
	}
	ak := AnswerKey{Kind: "bug", BugClass: "retry_timeout", Accepted: []string{"METASTABLE", "METASTABLE_STUCK"}, Locations: locs}
	r := Score(ak, ScoreInput{Method: "team", FindingStatus: "CONFIRMED", ConfirmedVerdict: []string{"METASTABLE_STUCK"}, HypClass: "retry_timeout", Evidence: []Evidence{{File: "./src/api/main.go", Line: 30}}})
	if !r.Found || r.MechanismCorrect == nil || !*r.MechanismCorrect {
		t.Fatalf("score %+v", r)
	}
	r = Score(ak, ScoreInput{Method: "team", FindingStatus: "CONFIRMED", ConfirmedVerdict: []string{"METASTABLE"}, HypClass: "retry_timeout", Evidence: []Evidence{{File: "src/api/main.go", Line: 99}}})
	if !r.Found || *r.MechanismCorrect {
		t.Fatalf("citation outside range must not score mechanism: %+v", r)
	}
	r = Score(ak, ScoreInput{Method: "sweep", FindingStatus: "CONFIRMED_UNEXPLAINED", ConfirmedVerdict: []string{"COLLAPSE_RECOVERED"}})
	if r.Found || r.MechanismCorrect != nil {
		t.Fatalf("wrong verdict class is not found; sweep has no mechanism: %+v", r)
	}
}

func TestRealAnswerKeysParse(t *testing.T) {
	root := filepath.Join("..", "targets")
	ents, err := os.ReadDir(root)
	if err != nil {
		t.Skip("no targets")
	}
	n := 0
	for _, e := range ents {
		dir := filepath.Join(root, e.Name())
		if _, err := os.Stat(filepath.Join(dir, "truth.yaml")); err != nil {
			continue
		}
		ak, err := LoadAnswerKey(dir)
		if err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		if ak.Kind == "bug" && (len(ak.Locations) == 0 || ak.Locations[0].LineEnd < ak.Locations[0].LineStart || len(ak.Accepted) == 0) {
			t.Fatalf("%s: bad answer key %+v", e.Name(), ak)
		}
		n++
	}
	if n < 15 {
		t.Fatalf("parsed %d answer keys, want 15", n)
	}
}
