//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// This test spins up 3 echo containers via docker (publishing on 127.0.0.1),
// starts rl-lb in-process, and verifies that least_conn balances load across
// the three upstreams and that a POST /config reload swaps policy.

func dockerBin() string { return "docker" }

func testImage(t *testing.T) string {
	t.Helper()
	tag := "redline-echo:test"
	out, err := exec.Command(dockerBin(), "images", "-q", tag).Output()
	if err == nil && strings.TrimSpace(string(out)) != "" {
		return tag
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatal(err)
	}
	ctxDir := strings.TrimSpace(string(root)) + "/bench/targets/echo"
	cmd := exec.Command(dockerBin(), "build", "-t", tag, ctxDir)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("docker build: %v", err)
	}
	return tag
}

// freePort returns an unused TCP port on 127.0.0.1.
func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := l.Addr().(*net.TCPAddr).Port
	l.Close()
	return p
}

type upContainer struct {
	id   string
	host string
}

func runEcho(t *testing.T, img, name string) upContainer {
	t.Helper()
	port := freePort(t)
	out, err := exec.Command(dockerBin(), "run", "-d",
		"--name", name,
		"--label", "redline.investigation=rllb-it",
		"--label", "redline.managed=true",
		"-p", fmt.Sprintf("127.0.0.1:%d:8080", port),
		"-e", "ECHO_NAME="+name,
		img,
	).Output()
	if err != nil {
		t.Fatalf("docker run %s: %v", name, err)
	}
	id := strings.TrimSpace(string(out))
	host := fmt.Sprintf("http://127.0.0.1:%d", port)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(host + "/healthz")
		if err == nil && resp.StatusCode == 200 {
			resp.Body.Close()
			return upContainer{id: id, host: host}
		}
		if resp != nil {
			resp.Body.Close()
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("echo %s never became healthy", name)
	return upContainer{}
}

func killContainer(id string) {
	_ = exec.Command(dockerBin(), "rm", "-f", id).Run()
}

func TestLBDistributesAcrossThreeAndReloadsConfig(t *testing.T) {
	img := testImage(t)
	var ups []upContainer
	t.Cleanup(func() {
		for _, u := range ups {
			killContainer(u.id)
		}
	})
	for i := 0; i < 3; i++ {
		name := fmt.Sprintf("rl-echo-dist-%d-%d", i, time.Now().UnixNano())
		ups = append(ups, runEcho(t, img, name))
	}
	cfg := &Config{
		Upstreams: []string{ups[0].host, ups[1].host, ups[2].host},
		Policy:    PolicyLeastConn,
	}
	port := freePort(t)
	ctrlPort := freePort(t)
	cfg.ListenAddr = fmt.Sprintf("127.0.0.1:%d", port)
	cfg.StatsAddr = fmt.Sprintf("127.0.0.1:%d", ctrlPort)
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	srv, err := newServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.start() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.shutdown(ctx)
	})
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	ctrlBase := fmt.Sprintf("http://127.0.0.1:%d", ctrlPort)
	waitHTTP(t, ctrlBase+"/healthz", 5*time.Second)
	waitTCP(t, cfg.ListenAddr, 5*time.Second)

	client := &http.Client{Timeout: 3 * time.Second}
	const total = 60
	for i := 0; i < total; i++ {
		resp, err := client.Get(base + "/")
		if err != nil {
			t.Fatalf("req %d: %v", i, err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("req %d: status %d", i, resp.StatusCode)
		}
	}
	sresp, err := http.Get(ctrlBase + "/_lb/stats")
	if err != nil {
		t.Fatal(err)
	}
	defer sresp.Body.Close()
	var stats struct {
		Policy    string `json:"policy"`
		Upstreams []struct {
			URL       string `json:"url"`
			TotalReqs int64  `json:"total_requests"`
		} `json:"upstreams"`
	}
	if err := json.NewDecoder(sresp.Body).Decode(&stats); err != nil {
		t.Fatal(err)
	}
	if len(stats.Upstreams) != 3 {
		t.Fatalf("stats.upstreams len = %d", len(stats.Upstreams))
	}
	var sum int64
	for _, u := range stats.Upstreams {
		sum += u.TotalReqs
		if u.TotalReqs < 10 {
			t.Fatalf("upstream %s only got %d reqs, expected >= 10 from least_conn", u.URL, u.TotalReqs)
		}
	}
	if sum != total {
		t.Fatalf("stats total = %d, want %d", sum, total)
	}

	// Reload config to round_robin and verify.
	newCfg, _ := json.Marshal(map[string]any{
		"upstreams": []string{ups[0].host, ups[1].host, ups[2].host},
		"policy":    "round_robin",
	})
	resp, err := http.Post(ctrlBase+"/config", "application/json", bytes.NewReader(newCfg))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("config reload status %d", resp.StatusCode)
	}
	sresp2, err := http.Get(ctrlBase + "/_lb/stats")
	if err != nil {
		t.Fatal(err)
	}
	var reloaded struct {
		Policy string `json:"policy"`
	}
	_ = json.NewDecoder(sresp2.Body).Decode(&reloaded)
	sresp2.Body.Close()
	if reloaded.Policy != "round_robin" {
		t.Fatalf("policy after reload = %q", reloaded.Policy)
	}
}

func waitHTTP(t *testing.T, url string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			resp.Body.Close()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("waiting for %s timed out", url)
}

func waitTCP(t *testing.T, addr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			conn.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("waiting for %s timed out", addr)
}
