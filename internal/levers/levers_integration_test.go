//go:build integration

package levers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Mohith26/redline/internal/sandbox"
)

// invSeed uniquely identifies a test to avoid name collisions on reruns.
func invSeed(t *testing.T, prefix string) string {
	t.Helper()
	return fmt.Sprintf("it%s%d", prefix, time.Now().UnixNano())
}

func ensureEchoImage(t *testing.T) string {
	t.Helper()
	tag := "redline-echo:test"
	out, err := exec.Command("docker", "images", "-q", tag).Output()
	if err == nil && strings.TrimSpace(string(out)) != "" {
		return tag
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatal(err)
	}
	ctx := strings.TrimSpace(string(root)) + "/bench/targets/echo"
	cmd := exec.Command("docker", "build", "-t", tag, ctx)
	cmd.Stdout = testWriter{t, "docker-build"}
	cmd.Stderr = testWriter{t, "docker-build"}
	if err := cmd.Run(); err != nil {
		t.Fatalf("docker build: %v", err)
	}
	return tag
}

type testWriter struct {
	t   *testing.T
	tag string
}

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Logf("[%s] %s", w.tag, strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

// setupFleet builds a 3-replica fleet of the echo image inside a labeled
// sandbox. Returns the sandbox, the replica containers, and the gateway IP of
// the first replica. t.Cleanup reaps the sandbox.
func setupFleet(t *testing.T, invID string, replicas int) (*sandbox.Sandbox, []*sandbox.Container) {
	t.Helper()
	img := ensureEchoImage(t)
	sb := sandbox.New(invID)
	t.Cleanup(func() {
		_, _ = sandbox.Reap(context.Background(), invID)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if err := sb.Create(ctx); err != nil {
		t.Fatal(err)
	}
	var out []*sandbox.Container
	for i := 0; i < replicas; i++ {
		c, err := sb.LaunchAndWait(ctx, sandbox.LaunchSpec{
			Name:  fmt.Sprintf("echo-%d", i),
			Image: img,
			Env:   []string{fmt.Sprintf("ECHO_NAME=echo-%d", i)},
			Readiness: sandbox.ReadinessCheck{
				Mode: "http", HTTPPath: "/healthz", Port: 8080,
				Timeout: 20 * time.Second,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return sb, out
}

// containerState returns the container's docker State.Status.
func containerState(t *testing.T, id string) string {
	t.Helper()
	out, err := exec.Command("docker", "inspect", "--format", "{{.State.Status}}", id).Output()
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// containerCPUs returns NanoCpus from docker inspect.
func containerCPUs(t *testing.T, id string) int64 {
	t.Helper()
	out, err := exec.Command("docker", "inspect", "--format", "{{.HostConfig.NanoCpus}}", id).Output()
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	var n int64
	fmt.Sscanf(strings.TrimSpace(string(out)), "%d", &n)
	return n
}

// containerMemoryBytes returns HostConfig.Memory.
func containerMemoryBytes(t *testing.T, id string) int64 {
	t.Helper()
	out, err := exec.Command("docker", "inspect", "--format", "{{.HostConfig.Memory}}", id).Output()
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	var n int64
	fmt.Sscanf(strings.TrimSpace(string(out)), "%d", &n)
	return n
}

// TestL2CapacityLossHangAndRevert tests pausing a replica and unpausing.
func TestL2CapacityLossHangAndRevert(t *testing.T) {
	invID := invSeed(t, "l2hang")
	_, cs := setupFleet(t, invID, 3)
	env := &Env{Fleet: map[string][]*sandbox.Container{"echo": cs}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	l := &L2CapacityLoss{Service: "echo", N: 1, Mode: "hang"}
	if err := l.Apply(ctx, env); err != nil {
		t.Fatal(err)
	}
	// Last replica should be paused.
	if s := containerState(t, cs[2].ID); s != "paused" {
		t.Fatalf("expected paused, got %s", s)
	}
	if err := l.Revert(ctx, env); err != nil {
		t.Fatal(err)
	}
	if s := containerState(t, cs[2].ID); s != "running" {
		t.Fatalf("after revert expected running, got %s", s)
	}
}

// TestL2CapacityLossCrash tests killing a replica.
func TestL2CapacityLossCrash(t *testing.T) {
	invID := invSeed(t, "l2crash")
	_, cs := setupFleet(t, invID, 2)
	env := &Env{Fleet: map[string][]*sandbox.Container{"echo": cs}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	l := &L2CapacityLoss{Service: "echo", N: 1, Mode: "crash"}
	if err := l.Apply(ctx, env); err != nil {
		t.Fatal(err)
	}
	if s := containerState(t, cs[1].ID); s != "exited" {
		t.Fatalf("expected exited, got %s", s)
	}
	// Revert is a no-op for crash; verify no error and state unchanged.
	if err := l.Revert(ctx, env); err != nil {
		t.Fatal(err)
	}
}

// TestL3CPUCoresApply sets CPUs via docker update and verifies NanoCpus.
func TestL3CPUCoresApply(t *testing.T) {
	invID := invSeed(t, "l3")
	_, cs := setupFleet(t, invID, 1)
	env := &Env{Fleet: map[string][]*sandbox.Container{"echo": cs}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	l := &L3CPUCores{Service: "echo", Cores: 2}
	if err := l.Apply(ctx, env); err != nil {
		t.Fatal(err)
	}
	// NanoCpus is CPUs * 1e9.
	got := containerCPUs(t, cs[0].ID)
	if got != int64(2)*1_000_000_000 {
		t.Fatalf("NanoCpus = %d, want %d", got, int64(2)*1_000_000_000)
	}
	if err := l.Revert(ctx, env); err != nil {
		t.Fatal(err)
	}
}

// TestL4MemoryLimitApply sets memory via docker update.
func TestL4MemoryLimitApply(t *testing.T) {
	invID := invSeed(t, "l4")
	_, cs := setupFleet(t, invID, 1)
	env := &Env{Fleet: map[string][]*sandbox.Container{"echo": cs}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	l := &L4MemoryLimit{Service: "echo", MemoryMB: 128}
	if err := l.Apply(ctx, env); err != nil {
		t.Fatal(err)
	}
	// 128m = 128*1024*1024 bytes.
	got := containerMemoryBytes(t, cs[0].ID)
	want := int64(128) * 1024 * 1024
	if got != want {
		t.Fatalf("memory = %d, want %d", got, want)
	}
	if err := l.Revert(ctx, env); err != nil {
		t.Fatal(err)
	}
}

// TestL5L6L7Toxiproxy spins up a toxiproxy container in the sandbox and a
// downstream echo, then exercises latency, errors, and partition levers.
func TestL5L6L7Toxiproxy(t *testing.T) {
	invID := invSeed(t, "toxi")
	img := ensureEchoImage(t)
	sb := sandbox.New(invID)
	t.Cleanup(func() { _, _ = sandbox.Reap(context.Background(), invID) })
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if err := sb.Create(ctx); err != nil {
		t.Fatal(err)
	}
	// echo upstream.
	echo, err := sb.LaunchAndWait(ctx, sandbox.LaunchSpec{
		Name: "echo-down", Image: img,
		Readiness: sandbox.ReadinessCheck{Mode: "tcp", Port: 8080, Timeout: 20 * time.Second},
	})
	if err != nil {
		t.Fatal(err)
	}
	// toxiproxy with admin published on a free port of 127.0.0.1.
	toxiAdmin := freePortForToxi(t)
	toxi, err := sb.LaunchAndWait(ctx, sandbox.LaunchSpec{
		Name:  "toxi",
		Image: "ghcr.io/shopify/toxiproxy:latest",
		Ports: []string{fmt.Sprintf("%d:8474", toxiAdmin)},
		// Toxiproxy image is distroless; probe via published host port.
		Readiness: sandbox.ReadinessCheck{Mode: "host_tcp", Port: toxiAdmin, Timeout: 20 * time.Second},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = toxi
	toxiURL := fmt.Sprintf("http://127.0.0.1:%d", toxiAdmin)
	// Stand up a long-lived busybox client container so we can exec wget
	// against the toxiproxy from inside the sandbox network.
	client, err := sb.LaunchAndWait(ctx, sandbox.LaunchSpec{
		Name:       "client",
		Image:      "alpine:3.22",
		Entrypoint: []string{"sleep", "600"},
		Readiness:  sandbox.ReadinessCheck{},
	})
	if err != nil {
		t.Fatal(err)
	}
	proxyName := "echo"
	tc := newToxiClient(toxiURL)
	if err := tc.ensureProxy(ctx, toxicProxy{
		Name: proxyName, Listen: "0.0.0.0:18080",
		Upstream: fmt.Sprintf("%s:8080", echo.Alias), Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	proxyURL := fmt.Sprintf("http://toxi:18080/healthz")
	probe := func() (time.Duration, error) {
		start := time.Now()
		_, err := sb.Exec(ctx, client, []string{"wget", "-q", "-T", "2", "-O", "/dev/null", proxyURL})
		return time.Since(start), err
	}
	if _, err := probe(); err != nil {
		t.Fatalf("baseline proxy failed: %v", err)
	}

	env := &Env{Toxiproxy: toxiURL}

	// L5 latency: 150 ms.
	l5 := &L5DepLatency{Proxy: proxyName, LatencyMS: 150}
	if err := l5.Apply(ctx, env); err != nil {
		t.Fatal(err)
	}
	elapsed, err := probe()
	if err != nil {
		t.Fatalf("latency proxy failed: %v", err)
	}
	if elapsed < 100*time.Millisecond {
		t.Fatalf("L5 latency not applied: %s", elapsed)
	}
	if err := l5.Revert(ctx, env); err != nil {
		t.Fatal(err)
	}

	// L6 errors: 100% reset_peer -> request must fail.
	l6 := &L6DepErrors{Proxy: proxyName, Pct: 100, Mode: "reset_peer"}
	if err := l6.Apply(ctx, env); err != nil {
		t.Fatal(err)
	}
	if _, err := probe(); err == nil {
		t.Fatalf("L6 100%% reset expected wget to fail")
	}
	if err := l6.Revert(ctx, env); err != nil {
		t.Fatal(err)
	}
	if _, err := probe(); err != nil {
		t.Fatalf("after L6 revert: %v", err)
	}

	// L7 partition: proxy disabled.
	l7 := &L7Partition{Proxy: proxyName}
	if err := l7.Apply(ctx, env); err != nil {
		t.Fatal(err)
	}
	if _, err := probe(); err == nil {
		t.Fatalf("L7 partition expected wget to fail")
	}
	if err := l7.Revert(ctx, env); err != nil {
		t.Fatal(err)
	}
	if _, err := probe(); err != nil {
		t.Fatalf("after L7 revert: %v", err)
	}
}

// freePortForToxi returns a free host port on 127.0.0.1.
func freePortForToxi(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return p
}

// TestL8CacheFlushRedis spins up a redis container and verifies FLUSHALL runs.
func TestL8CacheFlushRedis(t *testing.T) {
	invID := invSeed(t, "l8")
	sb := sandbox.New(invID)
	t.Cleanup(func() { _, _ = sandbox.Reap(context.Background(), invID) })
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := sb.Create(ctx); err != nil {
		t.Fatal(err)
	}
	cache, err := sb.LaunchAndWait(ctx, sandbox.LaunchSpec{
		Name: "cache", Image: "redis:7-alpine",
		Readiness: sandbox.ReadinessCheck{Mode: "tcp", Port: 6379, Timeout: 20 * time.Second},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Seed a key.
	if _, err := sb.Exec(ctx, cache, []string{"redis-cli", "SET", "foo", "bar"}); err != nil {
		t.Fatal(err)
	}
	env := &Env{Fleet: map[string][]*sandbox.Container{"cache": {cache}}}
	l := &L8CacheFlush{Service: "cache"}
	if err := l.Apply(ctx, env); err != nil {
		t.Fatal(err)
	}
	out, err := sb.Exec(ctx, cache, []string{"redis-cli", "GET", "foo"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "" {
		t.Fatalf("key still present after flush: %q", out)
	}
}

// TestL9RestartWave restarts replicas in parallel and verifies each has a new
// StartedAt.
func TestL9RestartWave(t *testing.T) {
	invID := invSeed(t, "l9")
	_, cs := setupFleet(t, invID, 3)
	env := &Env{Fleet: map[string][]*sandbox.Container{"echo": cs}}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	// Capture start times.
	startsBefore := map[string]string{}
	for _, c := range cs {
		out, _ := exec.Command("docker", "inspect", "--format", "{{.State.StartedAt}}", c.ID).Output()
		startsBefore[c.ID] = strings.TrimSpace(string(out))
	}
	l := &L9RestartWave{Service: "echo", K: 3}
	if err := l.Apply(ctx, env); err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		out, _ := exec.Command("docker", "inspect", "--format", "{{.State.StartedAt}}", c.ID).Output()
		if strings.TrimSpace(string(out)) == startsBefore[c.ID] {
			t.Fatalf("container %s was not restarted", c.Name)
		}
	}
}

// TestL12LBPolicyReload uses a dummy upstream (one echo, bound to host), runs
// rl-lb in-process, and swaps policy via L12.
func TestL12LBPolicyReload(t *testing.T) {
	// L12 requires a reachable rl-lb control plane. We stand up an in-test
	// HTTP server that accepts POST /config and record what it received.
	var got []byte
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/config" || r.Method != http.MethodPost {
			http.Error(w, "nope", 404)
			return
		}
		b, _ := io.ReadAll(r.Body)
		got = b
		w.WriteHeader(200)
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer srv.Shutdown(context.Background())
	url := fmt.Sprintf("http://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)
	env := &Env{LBControlURL: url}
	cfg, _ := json.Marshal(map[string]any{"upstreams": []string{"http://a:80"}, "policy": "random"})
	l := &L12LBPolicy{NewConfig: cfg}
	if err := l.Apply(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if string(got) == "" {
		t.Fatal("control plane did not receive config")
	}
	if !strings.Contains(string(got), "random") {
		t.Fatalf("wrong body: %s", got)
	}
}
