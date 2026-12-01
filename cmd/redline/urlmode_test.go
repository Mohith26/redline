package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"net/http"
	"net/http/httptest"

	"github.com/Mohith26/redline/internal/judge"
	"github.com/Mohith26/redline/internal/safety"
	"github.com/Mohith26/redline/internal/store"
)

func TestParseBudget(t *testing.T) {
	def := budgetSpec{Runs: 30, Tokens: 400000}
	cases := map[string]budgetSpec{
		"":                     def,
		"12":                   {Runs: 12, Tokens: 400000},
		"runs=5":               {Runs: 5, Tokens: 400000},
		"tokens=900":           {Runs: 30, Tokens: 900},
		"runs=4,tokens=1000":   {Runs: 4, Tokens: 1000},
		" tokens=0 , runs=2 ":  {Runs: 2, Tokens: 0},
		"runs=3,llm_tokens=77": {Runs: 3, Tokens: 77},
	}
	for in, want := range cases {
		got, err := parseBudget(in, def)
		if err != nil || got != want {
			t.Errorf("parseBudget(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, bad := range []string{"runs=0", "0", "-3", "runs=x", "rounds=3", "runs"} {
		if _, err := parseBudget(bad, def); err == nil {
			t.Errorf("parseBudget(%q) should fail", bad)
		}
	}
}

// TestRunBudgetFlagRecordedAndReported runs `redline run` up to the point the
// budget is recorded (the target has no compose file, so INTAKE fails fast),
// and checks the investigation row and budget.json carry the parsed budget.
func TestRunBudgetFlagRecordedAndReported(t *testing.T) {
	tgt := t.TempDir()
	os.WriteFile(filepath.Join(tgt, "target.yaml"), []byte("name: budgetprobe\nentry: api\nport: 8080\n"), 0o644)
	runs := t.TempDir()
	err := cmdRunImpl([]string{tgt, "--llm", "none", "--method", "sweep", "--runs-dir", runs, "--budget", "runs=7,tokens=1234", "--deadline", "20s"})
	if err == nil {
		t.Fatal("a target without compose.yaml or Dockerfile must fail INTAKE")
	}
	ents, _ := os.ReadDir(runs)
	if len(ents) != 1 {
		t.Fatalf("want one investigation dir, got %d", len(ents))
	}
	dir := filepath.Join(runs, ents[0].Name())
	s, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	inv, err := s.GetInvestigation(context.Background(), ents[0].Name())
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	if inv.BudgetJSON != `{"runs":7,"llm_tokens":1234,"llm_usd":0}` {
		t.Fatalf("budget_json=%s", inv.BudgetJSON)
	}
	var br budgetReport
	b, err := os.ReadFile(filepath.Join(dir, "budget.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &br); err != nil || br.Limit.Runs != 7 || br.Limit.Tokens != 1234 {
		t.Fatalf("budget.json: %s %v", b, err)
	}
}

func TestURLModeFlagsRejectedForLocalTargets(t *testing.T) {
	err := cmdRunImpl([]string{t.TempDir(), "--ownership-token", "x"})
	if err != errURLModeFlags {
		t.Fatalf("got %v", err)
	}
}

// ownedServer is a loopback service that publishes tok at the well-known
// path and counts every other request.
func ownedServer(tok string, hits *int64) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == safety.ChallengePath {
			if tok == "" {
				w.WriteHeader(404)
				return
			}
			w.Write([]byte(tok))
			return
		}
		atomic.AddInt64(hits, 1)
		w.WriteHeader(200)
	}))
}

// URL mode refuses before sending any traffic: no token, a wrong token, an
// unpublished token, and a cap above 50 without --i-own-this.
func TestURLModeRefusesWithoutProof(t *testing.T) {
	var hits int64
	tok := "redline-0123456789abcdef0123456789abcdef"
	srv := ownedServer(tok, &hits)
	defer srv.Close()
	var unpubHits int64
	unpub := ownedServer("", &unpubHits)
	defer unpub.Close()
	runs := t.TempDir()
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no token", []string{srv.URL, "--runs-dir", runs}, "no proof of ownership"},
		{"wrong token", []string{srv.URL, "--runs-dir", runs, "--ownership-token", tok + "00"}, "ownership not proven"},
		{"not published", []string{unpub.URL, "--runs-dir", runs, "--ownership-token", tok}, "ownership not proven"},
		{"cap without i-own-this", []string{srv.URL, "--runs-dir", runs, "--ownership-token", tok, "--max-rps", "100"}, "requires --i-own-this"},
		{"cap above ceiling", []string{srv.URL, "--runs-dir", runs, "--ownership-token", tok, "--max-rps", "900", "--i-own-this"}, "ceiling"},
	}
	for _, c := range cases {
		err := cmdRunImpl(c.args)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err=%v, want %q", c.name, err, c.want)
		}
	}
	if hits != 0 || unpubHits != 0 {
		t.Fatalf("refused runs must send no traffic: hits=%d unpub=%d", hits, unpubHits)
	}
	if ents, _ := os.ReadDir(runs); len(ents) != 0 {
		t.Fatalf("refused runs must not create an investigation: %d dirs", len(ents))
	}
}

// TestURLModeRunsWithProof proves ownership through the well-known file on a
// loopback httptest server and runs one real rl-load load step through
// `redline run <url>`, with rl-load's own --url-mode guard on.
func TestURLModeRunsWithProof(t *testing.T) {
	if testing.Short() {
		t.Skip("runs rl-load for about 15 s")
	}
	bin := t.TempDir()
	build := exec.Command("go", "build", "-o", filepath.Join(bin, "rl-load"), "../rl-load")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build rl-load: %v\n%s", err, out)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var hits int64
	tok := "redline-fedcba9876543210fedcba9876543210"
	srv := ownedServer(tok, &hits)
	defer srv.Close()
	runs := t.TempDir()
	res, err := runURLMode(context.Background(), srv.URL, urlModeOpts{
		RunsDir: runs, OwnershipToken: tok, Runs: 1, BaselineRPS: 20, SLOMS: 500,
		Thresholds: judge.DefaultThresholds(), RLLoadGuard: true,
		Phases: loadPhases{Warmup: 1, Baseline: 4, Trigger: 4, Recovery: 4},
	})
	if err != nil {
		t.Fatalf("url mode: %v", err)
	}
	if res.Proof.Method != "well_known" || len(res.Experiments) != 1 {
		t.Fatalf("result: %+v", res)
	}
	e := res.Experiments[0]
	if e.TriggerRPS > safety.DefaultMaxRPS || e.MaxOffered > safety.DefaultMaxRPS*1.5+10 {
		t.Fatalf("rate above the cap: %+v", e)
	}
	if e.Verdict != string(judge.Stable) {
		t.Fatalf("healthy owned target should be STABLE: %+v", e)
	}
	if atomic.LoadInt64(&hits) < 50 {
		t.Fatalf("expected real traffic, got %d requests", hits)
	}
	if _, err := os.Stat(filepath.Join(runs, res.InvestigationID, "urlmode.json")); err != nil {
		t.Fatal(err)
	}
	// The default ladder from a 40 RPS request is clamped to the 50 RPS cap.
	res2, err := runURLMode(context.Background(), srv.URL, urlModeOpts{
		RunsDir: runs, OwnershipToken: tok, Runs: 1, BaselineRPS: 400, SLOMS: 500,
		Thresholds: judge.DefaultThresholds(), RLLoadGuard: true,
		Phases: loadPhases{Warmup: 1, Baseline: 2, Trigger: 2, Recovery: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res2.Experiments[0].BaselineRPS != safety.DefaultMaxRPS || res2.Experiments[0].TriggerRPS > safety.DefaultMaxRPS {
		t.Fatalf("baseline not clamped: %+v", res2.Experiments[0])
	}
}

func TestCodeAccessFlagValidated(t *testing.T) {
	err := cmdRunImpl([]string{t.TempDir(), "--code-access", "everything"})
	if err == nil || !strings.Contains(err.Error(), "--code-access") {
		t.Fatalf("got %v", err)
	}
}

func TestRedoFromNeedsResumeAndValidState(t *testing.T) {
	if err := cmdRunImpl([]string{t.TempDir(), "--redo-from", "FIX"}); err == nil || !strings.Contains(err.Error(), "--resume") {
		t.Fatalf("got %v", err)
	}
	rc := &runCtx{}
	if err := rc.redoFrom(context.Background(), "BUILD"); err == nil {
		t.Fatal("BUILD is not a redo state")
	}
}
