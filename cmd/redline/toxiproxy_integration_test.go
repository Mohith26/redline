//go:build integration

// Section 7.2 / L5 end to end: bring up a fleet the way `redline run` does
// (BUILD + FLEET_UP), apply a 300 ms latency toxic to the entry->store edge
// through the fleet's toxiproxy, and check the latency measured from inside
// the entry container rises by 300 ms within 10%, then returns after revert.
//
//	REDLINE_TOXI_OUT=/abs/results/S_toxiproxy_edge.json go test -tags integration -run TestToxiproxyEdgeLatency -timeout 15m ./cmd/redline/
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Mohith26/redline/internal/levers"
)

const toxiProbe = `import time,urllib.request
ts=[]
for i in range(15):
    t=time.time(); urllib.request.urlopen("http://store:8081/", timeout=10).read(); ts.append((time.time()-t)*1000)
ts.sort(); print("%.1f" % ts[len(ts)//2])`

func medianMS(t *testing.T, ctx context.Context, id string) float64 {
	out, err := exec.CommandContext(ctx, "docker", "exec", id, "python", "-c", toxiProbe).CombinedOutput()
	if err != nil {
		t.Fatalf("probe: %v %s", err, out)
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		t.Fatalf("probe output %q", out)
	}
	return v
}

func TestToxiproxyEdgeLatency(t *testing.T) {
	if err := exec.Command("docker", "image", "inspect", "python:3.12-slim").Run(); err != nil {
		t.Skip("python:3.12-slim not local")
	}
	tgt := t.TempDir()
	serve := func(port int) string {
		return fmt.Sprintf(`["sh","-c","mkdir -p /srv && echo ok > /srv/healthz && cd /srv && exec python -m http.server %d"]`, port)
	}
	compose := "services:\n  gw:\n    image: python:3.12-slim\n    pull_policy: never\n    command: " + serve(8080) +
		"\n    environment:\n      STORE_URL: \"http://store:8081\"\n    ports: [\"8080:8080\"]\n    depends_on: [store]\n" +
		"  store:\n    image: python:3.12-slim\n    pull_policy: never\n    command: " + serve(8081) + "\n"
	os.WriteFile(filepath.Join(tgt, "compose.yaml"), []byte(compose), 0o644)
	os.WriteFile(filepath.Join(tgt, "target.yaml"), []byte("name: toxiprobe\nentry: gw\nport: 8080\nreplicas: 1\ndependencies: [store]\n"), 0o644)
	repo, _ := filepath.Abs("../..")
	wd, _ := os.Getwd()
	os.Chdir(repo)
	defer os.Chdir(wd)
	ctx := context.Background()
	rc, err := newRunCtx(ctx, tgt, "fast", "none", "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		rc.cleanup(c)
		cancel()
		rc.close()
	}()
	if err := rc.stepBuild(ctx); err != nil {
		t.Fatal(err)
	}
	if err := rc.stepFleetUp(ctx); err != nil {
		t.Fatal(err)
	}
	url := rc.toxiproxyURL(ctx)
	if !strings.HasPrefix(url, "http://127.0.0.1:") {
		t.Fatalf("toxiproxy admin not on loopback: %q", url)
	}
	fleet, err := rc.discoverFleet(ctx)
	if err != nil || len(fleet["gw"]) == 0 {
		t.Fatalf("fleet: %v %v", fleet, err)
	}
	gw := fleet["gw"][0].ID
	// Warm up, then measure.
	medianMS(t, ctx, gw)
	before := medianMS(t, ctx, gw)
	env := &levers.Env{Toxiproxy: url}
	lv := &levers.L5DepLatency{Proxy: "store", LatencyMS: 300}
	if err := lv.Apply(ctx, env); err != nil {
		t.Fatalf("apply L5: %v", err)
	}
	during := medianMS(t, ctx, gw)
	if err := lv.Revert(ctx, env); err != nil {
		t.Fatalf("revert L5: %v", err)
	}
	after := medianMS(t, ctx, gw)
	added := during - before
	pass := math.Abs(added-300) <= 30 && after < before+30
	res := map[string]any{
		"study":            "S_toxiproxy_edge",
		"title":            "Section 7.2: toxiproxy fronts each dependency edge; L5 latency on gw->store measured from inside gw",
		"command":          "REDLINE_TOXI_OUT=<path> go test -tags integration -run TestToxiproxyEdgeLatency -timeout 15m ./cmd/redline/",
		"toxic":            "latency 300 ms on proxy store (L5DepLatency)",
		"probe":            "median of 15 GET http://store:8081/ from inside the gw container",
		"median_before_ms": before, "median_during_ms": during, "median_after_ms": after,
		"added_ms": math.Round(added*10) / 10, "tolerance": "300 ms +/- 10%",
		"pass": pass, "ts": time.Now().Format(time.RFC3339),
	}
	if out := os.Getenv("REDLINE_TOXI_OUT"); out != "" {
		b, _ := json.MarshalIndent(res, "", "  ")
		os.WriteFile(out, append(b, '\n'), 0o644)
	}
	t.Logf("%+v", res)
	if !pass {
		t.Fatalf("latency toxic not reflected within 10%%: before %.1f during %.1f after %.1f", before, during, after)
	}
}
