// Package harness: zoo_validate_fleet.go builds the Section 7.2 fleet shape
// for a zoo target: the entry service scaled to N replicas (target.yaml
// replicas) behind rl-lb, Redline's own load balancer, with dependencies run
// once each. The target's compose.yaml stays the source of truth for the
// services; this file only writes a compose override on top of it:
//
//   - entry service: host ports removed, deploy.replicas = N
//   - rl-lb service: built from cmd/rl-lb, upstreams = every entry replica,
//     data port and control port published on ephemeral 127.0.0.1 ports
//   - every service labeled redline.managed=true and redline.investigation=<project>
package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Mohith26/redline/internal/levers"
	"github.com/Mohith26/redline/internal/sandbox"
)

// RLLBImage is the image tag the validator builds from cmd/rl-lb/Dockerfile.
const RLLBImage = "redline-rl-lb:zoo"

// LBDefaults is the fleet's default rl-lb configuration (spec 7.2):
// least_conn selection, rl-lb's default 5 s per-try upstream timeout (longer
// than every client timeout in the zoo, so the LB never adds a retry layer on
// slow responses), one retry-on-next-upstream (fires only on transport errors
// such as connection refused while a replica restarts, since a timed-out
// client cancels the proxied request), active /healthz checks every second,
// and passive outlier ejection off (optional in the spec).
type LBDefaults struct {
	Policy            string
	UpstreamTimeoutMS int
	RetryMax          int
	HealthIntervalMS  int
	HealthTimeoutMS   int
	HealthyThreshold  int
}

// DefaultLB returns the fleet's default LB settings.
func DefaultLB(sloMS int) LBDefaults {
	_ = sloMS
	return LBDefaults{
		Policy:            "least_conn",
		UpstreamTimeoutMS: 5000,
		RetryMax:          1,
		HealthIntervalMS:  1000,
		HealthTimeoutMS:   300,
		HealthyThreshold:  2,
	}
}

// Fleet is a running compose project in the spec fleet shape.
type Fleet struct {
	Dir          string
	Project      string
	ComposeFile  string
	Override     string
	LBConfigPath string
	Target       ZooTarget
	LB           LBDefaults
	EntryURL     string // http://127.0.0.1:<lb data port>
	LBControlURL string // http://127.0.0.1:<lb control port>
	Containers   map[string][]*sandbox.Container
}

func (f *Fleet) composeArgs(sub ...string) []string {
	args := []string{"compose", "-f", f.ComposeFile, "-f", f.Override, "--project-name", f.Project}
	return append(args, sub...)
}

// lbConfigJSON renders the rl-lb config for the fleet with the given policy.
func (f *Fleet) lbConfigJSON(policy string) []byte {
	ups := make([]string, 0, f.Target.Replicas)
	for i := 1; i <= f.Target.Replicas; i++ {
		ups = append(ups, fmt.Sprintf("http://%s-%s-%d:%d", f.Project, f.Target.Entry, i, f.Target.Port))
	}
	cfg := map[string]any{
		"listen_addr":      ":8080",
		"stats_addr":       ":9090",
		"upstreams":        ups,
		"policy":           policy,
		"upstream_timeout": fmt.Sprintf("%dms", f.LB.UpstreamTimeoutMS),
		"retry":            map[string]any{"enabled": f.LB.RetryMax > 0, "max_retries": f.LB.RetryMax},
		"outlier_ejection": map[string]any{"enabled": false},
		"active_health": map[string]any{
			"enabled":           true,
			"path":              "/healthz",
			"interval":          fmt.Sprintf("%dms", f.LB.HealthIntervalMS),
			"timeout":           fmt.Sprintf("%dms", f.LB.HealthTimeoutMS),
			"healthy_threshold": f.LB.HealthyThreshold,
		},
	}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	return b
}

// RLLBTransportPatch documents the one change the validator applies to
// cmd/rl-lb before building its image. Upstream proxyOnce builds a new
// http.Transport per request; each one keeps its idle upstream connection
// open for 60 s, so at ~100 rps the LB holds thousands of sockets and every
// request starts failing after about 70 s (observed at t=73-74 s in two
// clean-go smoke runs, 2026-11-30). The patch reuses one shared Transport;
// the per-request context deadline (UpstreamTimeout) still bounds each try.
const RLLBTransportPatch = "cmd/rl-lb/server.go proxyOnce: Transport: &http.Transport{...} per request -> one shared *http.Transport (DialContext 2 s, MaxIdleConnsPerHost 256, IdleConnTimeout 60 s)"

var transportBlockRE = regexp.MustCompile(`Transport: &http\.Transport\{[\s\S]*?\n\t\t\},`)

const zooTransportGo = `package main

import (
	"net"
	"net/http"
	"time"
)

var zooSharedTransport = &http.Transport{
	DialContext:         (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
	MaxIdleConns:        2048,
	MaxIdleConnsPerHost: 256,
	IdleConnTimeout:     60 * time.Second,
}
`

// EnsureRLLBImage builds the rl-lb image once, from a temporary copy of
// cmd/rl-lb (cmd/ itself is not modified). RLLBTransportPatch is applied
// only if server.go still builds a Transport per request; since be98cce
// cmd/rl-lb shares one upstream Transport and answers 502 on transport
// errors, so the image is built from cmd/rl-lb unmodified.
func EnsureRLLBImage(ctx context.Context, repoRoot string, force bool) error {
	if !force {
		if err := exec.CommandContext(ctx, "docker", "image", "inspect", RLLBImage).Run(); err == nil {
			return nil
		}
	}
	tmp, err := os.MkdirTemp("", "rl-lb-zoo-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, f := range []string{"go.mod", "go.sum"} {
		b, err := os.ReadFile(filepath.Join(repoRoot, f))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(tmp, f), b, 0o644); err != nil {
			return err
		}
	}
	src := filepath.Join(repoRoot, "cmd", "rl-lb")
	dst := filepath.Join(tmp, "cmd", "rl-lb")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	ents, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	patched := false
	for _, e := range ents {
		n := e.Name()
		if e.IsDir() || strings.HasSuffix(n, "_test.go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(src, n))
		if err != nil {
			return err
		}
		if n == "server.go" && transportBlockRE.Match(b) {
			b = append(transportBlockRE.ReplaceAll(b, []byte("Transport: zooSharedTransport,")), []byte("\nvar _ net.Dialer\n")...)
			patched = true
		}
		if err := os.WriteFile(filepath.Join(dst, n), b, 0o644); err != nil {
			return err
		}
	}
	if patched {
		if err := os.WriteFile(filepath.Join(dst, "zoo_transport.go"), []byte(zooTransportGo), 0o644); err != nil {
			return err
		}
	}
	return run(ctx, "docker", "build", "-q", "-t", RLLBImage, "--label", "redline.managed=true",
		"-f", filepath.Join(dst, "Dockerfile"), tmp)
}

// NewFleet writes the override + LB config for a target. It does not start anything.
func NewFleet(dir, workDir, project string, tgt ZooTarget) (*Fleet, error) {
	f := &Fleet{
		Dir:         dir,
		Project:     project,
		ComposeFile: filepath.Join(dir, "compose.yaml"),
		Target:      tgt,
		LB:          DefaultLB(tgt.SLOMs),
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, err
	}
	f.LBConfigPath = filepath.Join(workDir, "lb.json")
	if err := os.WriteFile(f.LBConfigPath, f.lbConfigJSON(f.LB.Policy), 0o644); err != nil {
		return nil, err
	}
	f.Override = filepath.Join(workDir, "fleet.override.yaml")
	var sb strings.Builder
	sb.WriteString("services:\n")
	sb.WriteString("  " + tgt.Entry + ":\n")
	sb.WriteString("    ports: !reset []\n")
	sb.WriteString("    deploy:\n")
	sb.WriteString("      replicas: " + strconv.Itoa(tgt.Replicas) + "\n")
	sb.WriteString("    labels:\n")
	sb.WriteString("      redline.managed: \"true\"\n")
	sb.WriteString("      redline.investigation: \"" + project + "\"\n")
	for _, d := range tgt.Dependencies {
		sb.WriteString("  " + d + ":\n")
		sb.WriteString("    labels:\n")
		sb.WriteString("      redline.managed: \"true\"\n")
		sb.WriteString("      redline.investigation: \"" + project + "\"\n")
	}
	sb.WriteString("  rl-lb:\n")
	sb.WriteString("    image: " + RLLBImage + "\n")
	sb.WriteString("    labels:\n")
	sb.WriteString("      redline.managed: \"true\"\n")
	sb.WriteString("      redline.investigation: \"" + project + "\"\n")
	sb.WriteString("    environment:\n")
	sb.WriteString("      RL_LB_CONFIG: /etc/rl-lb/config.json\n")
	sb.WriteString("    volumes:\n")
	sb.WriteString("      - \"" + f.LBConfigPath + ":/etc/rl-lb/config.json:ro\"\n")
	sb.WriteString("    ports:\n")
	sb.WriteString("      - \"127.0.0.1::8080\"\n")
	sb.WriteString("      - \"127.0.0.1::9090\"\n")
	// 512m: with ~1000 proxied requests in flight (slow targets under a
	// surge with client retries) rl-lb needs more than 128m; at 128m it
	// was OOM-killed mid-run (poolhog, 2026-11-30 19:10), which stalled
	// the generator and left the fleet with no LB.
	sb.WriteString("    mem_limit: 512m\n")
	sb.WriteString("    depends_on: [" + tgt.Entry + "]\n")
	if err := os.WriteFile(f.Override, []byte(sb.String()), 0o644); err != nil {
		return nil, err
	}
	return f, nil
}

// Build builds the target images (once per validator process).
func (f *Fleet) Build(ctx context.Context) error {
	bctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	return run(bctx, "docker", f.composeArgs("build", "-q")...)
}

// Up starts a fresh fleet (no build), discovers ports and containers, and
// waits until requests through rl-lb succeed against every replica.
func (f *Fleet) Up(ctx context.Context) error {
	uctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	if err := run(uctx, "docker", f.composeArgs("up", "-d", "--no-build", "--remove-orphans", "--force-recreate")...); err != nil {
		return fmt.Errorf("compose up: %w", err)
	}
	dp, err := f.port(uctx, "rl-lb", 8080)
	if err != nil {
		return err
	}
	cp, err := f.port(uctx, "rl-lb", 9090)
	if err != nil {
		return err
	}
	f.EntryURL = fmt.Sprintf("http://127.0.0.1:%d", dp)
	f.LBControlURL = fmt.Sprintf("http://127.0.0.1:%d", cp)
	if err := f.discover(uctx); err != nil {
		return err
	}
	if n := len(f.Containers[f.Target.Entry]); n != f.Target.Replicas {
		return fmt.Errorf("expected %d %s replicas, found %d", f.Target.Replicas, f.Target.Entry, n)
	}
	return f.waitReady(uctx, 90*time.Second)
}

// Down removes the fleet including volumes, so the next repeat starts clean.
func (f *Fleet) Down(ctx context.Context) error {
	dctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return run(dctx, "docker", f.composeArgs("down", "-v", "--remove-orphans", "-t", "2")...)
}

func (f *Fleet) port(ctx context.Context, svc string, p int) (int, error) {
	out, err := runOut(ctx, "docker", f.composeArgs("port", svc, strconv.Itoa(p))...)
	if err != nil {
		return 0, fmt.Errorf("compose port %s %d: %w", svc, p, err)
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if i := strings.LastIndex(line, ":"); i >= 0 {
			if n, err := strconv.Atoi(strings.TrimSpace(line[i+1:])); err == nil && n > 0 {
				return n, nil
			}
		}
	}
	return 0, fmt.Errorf("parse port from %q", out)
}

func (f *Fleet) discover(ctx context.Context) error {
	out, err := runOut(ctx, "docker", f.composeArgs("ps", "--format", "json")...)
	if err != nil {
		return err
	}
	type psRow struct {
		Name    string `json:"Name"`
		ID      string `json:"ID"`
		Service string `json:"Service"`
	}
	var rows []psRow
	trim := strings.TrimSpace(out)
	if strings.HasPrefix(trim, "[") {
		if err := json.Unmarshal([]byte(trim), &rows); err != nil {
			return err
		}
	} else {
		dec := json.NewDecoder(strings.NewReader(trim))
		for dec.More() {
			var r psRow
			if err := dec.Decode(&r); err != nil {
				return err
			}
			rows = append(rows, r)
		}
	}
	fleet := map[string][]*sandbox.Container{}
	for _, r := range rows {
		fleet[r.Service] = append(fleet[r.Service], &sandbox.Container{ID: r.ID, Name: r.Name, Alias: r.Service})
	}
	for _, cs := range fleet {
		sort.Slice(cs, func(i, j int) bool { return cs[i].Name < cs[j].Name })
	}
	f.Containers = fleet
	return nil
}

// LeverEnv returns the levers.Env the engine's lever implementations act on.
func (f *Fleet) LeverEnv() *levers.Env {
	return &levers.Env{
		Fleet:         f.Containers,
		LBControlURL:  f.LBControlURL,
		FlushCommands: f.Target.FlushCommands,
	}
}

// waitReady sends requests through rl-lb until 4*N consecutive requests
// succeed (round robin touches every replica several times).
func (f *Fleet) waitReady(ctx context.Context, timeout time.Duration) error {
	client := &http.Client{Timeout: 2 * time.Second}
	path := expandProbePath(f.Target.Mix[0].Path)
	method := f.Target.Mix[0].Method
	need := 4 * f.Target.Replicas
	ok := 0
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(ctx, method, f.EntryURL+path, nil)
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				ok++
				if ok >= need {
					return nil
				}
				continue
			}
			last = resp.Status
		} else {
			last = err.Error()
		}
		ok = 0
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return fmt.Errorf("fleet not ready through rl-lb within %s (last: %s)", timeout, last)
}

// RestartCounts returns docker's RestartCount per entry replica (restarts by
// a restart policy; docker restart by a lever does not increment it).
func (f *Fleet) RestartCounts(ctx context.Context) int {
	total := 0
	for _, c := range f.Containers[f.Target.Entry] {
		out, err := runOut(ctx, "docker", "inspect", "-f", "{{.RestartCount}}", c.ID)
		if err == nil {
			total += atoiSafe(strings.TrimSpace(out))
		}
	}
	return total
}

// AllUpstreamsDown asks rl-lb whether every upstream is currently ejected.
func (f *Fleet) AllUpstreamsDown(ctx context.Context) bool {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(f.LBControlURL + "/_lb/stats")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var doc struct {
		Upstreams []struct {
			EjectedUntil string `json:"ejected_until"`
		} `json:"upstreams"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil || len(doc.Upstreams) == 0 {
		return false
	}
	now := time.Now()
	for _, s := range doc.Upstreams {
		if s.EjectedUntil == "" {
			return false
		}
		t, err := time.Parse(time.RFC3339Nano, s.EjectedUntil)
		if err != nil || !t.After(now) {
			return false
		}
	}
	return true
}

func expandProbePath(p string) string {
	var sb strings.Builder
	for i := 0; i < len(p); i++ {
		if p[i] == '{' {
			j := strings.IndexByte(p[i:], '}')
			if j > 0 {
				name := p[i+1 : i+j]
				if name == "word" || name == "q" {
					sb.WriteString("alpha")
				} else {
					sb.WriteString("1")
				}
				i += j
				continue
			}
		}
		sb.WriteByte(p[i])
	}
	return sb.String()
}

// --- small exec helpers ---

func run(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 600 {
			msg = msg[len(msg)-600:]
		}
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args[:min(3, len(args))], " "), err, msg)
	}
	return nil
}

func runOut(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.Output()
	return string(out), err
}
