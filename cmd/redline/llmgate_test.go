package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLLMGateWaitsForTrialsAndMarksCall(t *testing.T) {
	t.Setenv("REDLINE_LLM_GATE", "on")
	t.Setenv("REDLINE_LLM_GATE_WAIT_S", "30")
	old, oldDir := generatorsRunning, llmGateDir
	t.Cleanup(func() { generatorsRunning, llmGateDir = old, oldDir })
	llmGateDir = filepath.Join(t.TempDir(), "gate")
	polls := 0
	generatorsRunning = func(context.Context) int {
		polls++
		if polls < 2 {
			return 1 // one trial still running on the first poll
		}
		return 0
	}
	done := enterLLM(context.Background())
	if polls < 2 {
		t.Fatalf("model call did not wait for the running trial (polls=%d)", polls)
	}
	if !llmActive() {
		t.Fatal("no marker while the model call is active")
	}
	// A trial now waits for the marker; release it shortly.
	go func() { time.Sleep(200 * time.Millisecond); done() }()
	t0 := time.Now()
	waitNoLLM(context.Background())
	if time.Since(t0) < 150*time.Millisecond || llmActive() {
		t.Fatalf("trial did not wait for the model call (%v)", time.Since(t0))
	}
}

func TestLLMGateIgnoresStaleMarkers(t *testing.T) {
	t.Setenv("REDLINE_LLM_GATE", "on")
	oldDir := llmGateDir
	t.Cleanup(func() { llmGateDir = oldDir })
	llmGateDir = t.TempDir()
	p := filepath.Join(llmGateDir, "1-1")
	_ = os.WriteFile(p, []byte("x"), 0o644)
	old := time.Now().Add(-20 * time.Minute)
	_ = os.Chtimes(p, old, old)
	if llmActive() {
		t.Fatal("stale marker blocks trials")
	}
}

func TestPostModelWindow(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 12, 1, h, m, 0, 0, time.Local) }
	t.Setenv("REDLINE_POST_MODEL", "big")
	if got := postModelAt("small", at(1, 0)); got != "big" {
		t.Fatalf("no window: POST_MODEL must override, got %q", got)
	}
	t.Setenv("REDLINE_MODEL_WINDOWS", "02:00-03:30")
	t.Setenv("REDLINE_POST_FALLBACK", "small")
	if got := postModelAt("small", at(2, 30)); got != "big" {
		t.Fatalf("in window got %q", got)
	}
	if got := postModelAt("big", at(3, 31)); got != "small" {
		t.Fatalf("after window got %q", got)
	}
}

func TestLLMGateConcurrencyCap(t *testing.T) {
	t.Setenv("REDLINE_LLM_GATE", "on")
	t.Setenv("REDLINE_LLM_GATE_WAIT_S", "30")
	t.Setenv("REDLINE_LLM_MAX_CONCURRENT", "2")
	old, oldDir := generatorsRunning, llmGateDir
	t.Cleanup(func() { generatorsRunning, llmGateDir = old, oldDir })
	llmGateDir = t.TempDir()
	generatorsRunning = func(context.Context) int { return 0 }
	a := enterLLM(context.Background())
	b := enterLLM(context.Background())
	if activeCalls() != 2 {
		t.Fatalf("active=%d", activeCalls())
	}
	go func() { time.Sleep(300 * time.Millisecond); a() }()
	t0 := time.Now()
	c := enterLLM(context.Background())
	if time.Since(t0) < 250*time.Millisecond {
		t.Fatal("third call did not wait for a free slot")
	}
	b()
	c()
	if activeCalls() != 0 || llmActive() {
		t.Fatal("markers left behind")
	}
}
