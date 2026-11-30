package api

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Mohith26/redline/schemas"
)

// fixtureRuns is a copy of a real `redline run` investigation directory.
const fixtureRuns = "../replay/testdata/runs"
const fixtureInv = "inv_20261130092945_46346"

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(NewServerWith(Options{RunsDir: fixtureRuns}))
	t.Cleanup(srv.Close)
	return srv
}

func getJSON(t *testing.T, url string, into any) int {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if into != nil && res.StatusCode == 200 {
		if err := json.NewDecoder(res.Body).Decode(into); err != nil {
			t.Fatal(err)
		}
	}
	return res.StatusCode
}

func TestInvestigationsListFromDisk(t *testing.T) {
	srv := newTestServer(t)
	var body struct {
		Investigations []Investigation `json:"investigations"`
	}
	if code := getJSON(t, srv.URL+"/api/investigations", &body); code != 200 {
		t.Fatalf("status %d", code)
	}
	if len(body.Investigations) != 1 || body.Investigations[0].ID != fixtureInv {
		t.Fatalf("expected the fixture investigation, got %+v", body.Investigations)
	}
	inv := body.Investigations[0]
	if inv.Target == "" || inv.Target != filepath.Base(inv.TargetRef) || !inv.Done || len(inv.Runs) != 13 {
		t.Fatalf("unexpected summary: target=%q done=%v runs=%d", inv.Target, inv.Done, len(inv.Runs))
	}
	// Runs are attributed to the orchestrator step that was active when
	// they started, from the recorded event timestamps.
	phases := map[string]int{}
	for _, r := range inv.Runs {
		phases[r.Phase]++
	}
	if phases["BASELINE"] != 1 || phases["VERIFY"] != 4 {
		t.Fatalf("unexpected phase attribution %v", phases)
	}
	if inv.KeyRun != "agg-100-1796031468067608000" {
		t.Fatalf("key run should be the measured collapse, got %s", inv.KeyRun)
	}
}

func TestUnknownIDsAre404(t *testing.T) {
	srv := newTestServer(t)
	for _, p := range []string{"/api/investigations/demo", "/api/findings/demo", "/api/replay/demo",
		"/api/live/demo", "/api/replay/" + fixtureInv + "?run=nope", "/api/investigations/..%2f..%2fetc"} {
		res, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 404 {
			t.Fatalf("%s: expected 404, got %d", p, res.StatusCode)
		}
	}
	// No runs dir: nothing is served, not a demo.
	bare := httptest.NewServer(NewServer())
	defer bare.Close()
	var body struct {
		Investigations []any `json:"investigations"`
	}
	getJSON(t, bare.URL+"/api/investigations", &body)
	if len(body.Investigations) != 0 {
		t.Fatalf("expected no investigations without --runs-dir, got %d", len(body.Investigations))
	}
}

func TestFindingViewFromArtifacts(t *testing.T) {
	srv := newTestServer(t)
	var fv struct {
		HeadlineParts []headlinePart `json:"headline_parts"`
		Cards         []caseCard     `json:"cards"`
		Fix           *fixView       `json:"fix"`
		FixRun        string         `json:"fix_run"`
		FixRunNote    string         `json:"fix_run_note"`
		Repro         *reproView     `json:"repro"`
		Finding       map[string]any `json:"finding"`
		Provenance    map[string]any `json:"provenance"`
	}
	if code := getJSON(t, srv.URL+"/api/findings/find_"+fixtureInv, &fv); code != 200 {
		t.Fatalf("status %d", code)
	}
	if fv.Finding["confirmed"] != false {
		t.Fatalf("finding confirmed flag must be passed through, got %v", fv.Finding["confirmed"])
	}
	linked := 0
	for _, p := range fv.HeadlineParts {
		if p.Run != "" {
			linked++
		}
	}
	if linked == 0 {
		t.Fatal("expected headline numbers linked to runs")
	}
	if len(fv.Cards) != 1 || len(fv.Cards[0].Evidence) != 2 || fv.Cards[0].Evidence[0].Excerpt == nil {
		t.Fatalf("expected one card with two evidence excerpts, got %+v", fv.Cards)
	}
	ex := fv.Cards[0].Evidence[0].Excerpt
	if !strings.Contains(strings.Join(ex.Lines, "\n"), "for i := 0; i < 3; i++") {
		t.Fatalf("excerpt does not contain the cited line: %v", ex.Lines)
	}
	if fv.Fix == nil || !strings.Contains(fv.Fix.Patch, "src/api/main.go") {
		t.Fatal("expected the recorded fix.patch")
	}
	if fv.FixRun == "" || !strings.Contains(fv.FixRunNote, "no verify run was recorded at the collapse load") {
		t.Fatalf("fix overlay must disclose the load mismatch, got %q / %q", fv.FixRun, fv.FixRunNote)
	}
	if fv.Repro == nil || fv.Repro.Command == "" {
		t.Fatal("expected repro scenario and command")
	}
}

func TestReplayBundleValidSchema(t *testing.T) {
	srv := newTestServer(t)
	req, _ := http.NewRequest("GET", srv.URL+"/api/replay/"+fixtureInv, nil)
	req.Header.Set("Accept-Encoding", "identity")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	raw, _ := io.ReadAll(res.Body)
	v, err := schemas.Get()
	if err != nil {
		t.Fatal(err)
	}
	if err := v.ValidateJSON(schemas.KindReplay, raw); err != nil {
		t.Fatalf("bundle fails schema: %v", err)
	}
}

func TestFeaturedIsDataDriven(t *testing.T) {
	srv := newTestServer(t)
	var f map[string]any
	if code := getJSON(t, srv.URL+"/api/featured", &f); code != 200 {
		t.Fatalf("status %d", code)
	}
	if f["id"] != fixtureInv || !strings.Contains(f["reason"].(string), "baseline goodput") {
		t.Fatalf("unexpected featured %v", f)
	}
}

func TestRecordedSSEStream(t *testing.T) {
	srv := newTestServer(t)
	res, err := http.Get(srv.URL + "/api/live/" + fixtureInv + "?speed=1000")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content type %q", ct)
	}
	counts := map[string]int{}
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 0, 1<<16), 1<<22)
	deadline := time.Now().Add(60 * time.Second)
	for sc.Scan() && time.Now().Before(deadline) {
		line := sc.Text()
		if strings.HasPrefix(line, "event: ") {
			counts[strings.TrimPrefix(line, "event: ")]++
			if line == "event: done" {
				break
			}
		}
	}
	if counts["mode"] != 1 || counts["topology"] != 1 || counts["phase"] != 24 || counts["run"] != 13 || counts["done"] != 1 {
		t.Fatalf("unexpected event counts %v", counts)
	}
	if counts["frame"] < 13*58 {
		t.Fatalf("expected every recorded row as a frame, got %d", counts["frame"])
	}
}

func TestStartErrorsAreReported(t *testing.T) {
	srv := httptest.NewServer(NewServerWith(Options{RunsDir: t.TempDir(), Start: func(target, profile, method string) (string, error) {
		return "", errors.New("docker is not running")
	}}))
	defer srv.Close()
	res, err := http.Post(srv.URL+"/api/investigations", "application/json", strings.NewReader(`{"target":"bench/targets/x"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(res.Body).Decode(&body)
	if res.StatusCode != 502 || body["error"] != "docker is not running" {
		t.Fatalf("expected the real error, got %d %v", res.StatusCode, body)
	}
	res2, _ := http.Post(srv.URL+"/api/investigations", "application/json", strings.NewReader(`{"target":""}`))
	if res2.StatusCode != 400 {
		t.Fatalf("empty target should be 400, got %d", res2.StatusCode)
	}
}

func TestSPAFallback(t *testing.T) {
	srv := newTestServer(t)
	res, err := http.Get(srv.URL + "/finding/anything")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	want := 200
	if len(missingWebAssets(WebDist())) > 0 {
		want = 503
	}
	if res.StatusCode != want || !strings.Contains(strings.ToLower(string(body)), "<html") {
		t.Fatalf("SPA fallback failed: %d (want %d)", res.StatusCode, want)
	}
}

func TestMissingWebAssetsDetected(t *testing.T) {
	idx := []byte(`<html><script type="module" src="/assets/index-A.js"></script><link rel="stylesheet" href="/assets/index-B.css"></html>`)
	built := fstest.MapFS{"index.html": {Data: idx}, "assets/index-A.js": {Data: []byte("x")}, "assets/index-B.css": {Data: []byte("y")}}
	if m := missingWebAssets(built); len(m) != 0 {
		t.Fatalf("built tree reported missing %v", m)
	}
	bare := fstest.MapFS{"index.html": {Data: idx}}
	if m := missingWebAssets(bare); len(m) != 2 {
		t.Fatalf("bare tree: missing=%v", m)
	}
}
