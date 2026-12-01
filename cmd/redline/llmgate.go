// llmgate.go keeps model calls and trials from overlapping on the shared
// host (a local model call loads the CPU/GPU and skews trial latency):
//
//   - before a model call, wait (up to REDLINE_LLM_GATE_WAIT_S, default 600 s)
//     until no Redline load generator container (label
//     redline.role=generator) is running, holding a marker file in
//     /tmp/redline-llm-active from before that wait until the call ends;
//   - before a trial, waitHostLoad also waits (up to the same limit) while
//     any fresh marker exists.
//
// At most REDLINE_LLM_MAX_CONCURRENT (default 2) calls run at once across
// processes. REDLINE_LLM_GATE=off disables all of this (it is off under go test unless
// REDLINE_LLM_GATE=on). Markers older than 15 minutes are
// ignored (a crashed process cannot block trials forever).
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var llmGateDir = "/tmp/redline-llm-active"

var llmGateSeq atomic.Int64

func llmGateOn() bool {
	if testing.Testing() && os.Getenv("REDLINE_LLM_GATE") != "on" {
		return false
	}
	return os.Getenv("REDLINE_LLM_GATE") != "off"
}

func llmGateLimit() time.Duration {
	if v, err := strconv.Atoi(os.Getenv("REDLINE_LLM_GATE_WAIT_S")); err == nil && v >= 0 {
		return time.Duration(v) * time.Second
	}
	return 600 * time.Second
}

// generatorsRunning reports how many Redline load generators are running.
// Tests replace it.
var generatorsRunning = func(ctx context.Context) int {
	out, err := runCmdCombinedQuiet(ctx, "docker", []string{"ps", "-q", "--filter", "label=redline.role=generator"}, 30*time.Second)
	if err != nil {
		return 0
	}
	return len(strings.Fields(out))
}

// enterLLM waits for running trials to finish and marks a model call as
// active; the returned func clears the marker.
func enterLLM(ctx context.Context) func() {
	if !llmGateOn() {
		return func() {}
	}
	// Mark first, so no new trial starts while this call waits for the
	// running ones to finish.
	_ = os.MkdirAll(llmGateDir, 0o777)
	p := filepath.Join(llmGateDir, fmt.Sprintf("%d-%d", os.Getpid(), llmGateSeq.Add(1)))
	_ = os.WriteFile(p, []byte(time.Now().Format(time.RFC3339)), 0o644)
	t0 := time.Now()
	for generatorsRunning(ctx) > 0 && time.Since(t0) < llmGateLimit() && ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
	// At most REDLINE_LLM_MAX_CONCURRENT (default 2) model calls run at once
	// across Redline processes.
	for activeCalls() >= llmMaxConcurrent() && time.Since(t0) < llmGateLimit() && ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
	run := p + ".run"
	if os.Rename(p, run) == nil {
		p = run
	}
	if w := time.Since(t0); w > 5*time.Second {
		fmt.Printf("[LLM] waited %.0fs for running trials (and the concurrency cap) before a model call\n", w.Seconds())
	}
	return func() { _ = os.Remove(p) }
}

// llmActive reports whether a fresh model-call marker exists.
func llmActive() bool {
	ents, err := os.ReadDir(llmGateDir)
	if err != nil {
		return false
	}
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) < 15*time.Minute {
			return true
		}
	}
	return false
}

// waitNoLLM blocks a trial while a model call is active (bounded).
func waitNoLLM(ctx context.Context) {
	if !llmGateOn() {
		return
	}
	t0 := time.Now()
	for llmActive() && time.Since(t0) < llmGateLimit() && ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-time.After(3 * time.Second):
		}
	}
	if w := time.Since(t0); w > 3*time.Second {
		fmt.Printf("[RUN] waited %.0fs for a model call to finish before the trial\n", w.Seconds())
	}
}

func llmMaxConcurrent() int {
	if v, err := strconv.Atoi(os.Getenv("REDLINE_LLM_MAX_CONCURRENT")); err == nil && v > 0 {
		return v
	}
	return 2
}

// activeCalls counts fresh markers of model calls that are running (not
// waiting).
func activeCalls() int {
	ents, err := os.ReadDir(llmGateDir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".run") {
			continue
		}
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) < 15*time.Minute {
			n++
		}
	}
	return n
}
