// Package fixer applies candidate patches and verifies they move the edge
// (spec Section 13). The fixer uses a git worktree of the target at the
// investigated commit, applies the diff, rebuilds, reruns the repro, and
// re-traces the edge along the most sensitive lever.
//
// Only unified diffs touching at most 3 files are allowed.
package fixer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Fix is the input bundle.
type Fix struct {
	FindingID       string
	TargetWorktree  string // path to a dedicated git worktree at the target commit
	Patch           []byte // unified diff
	BuildCmd        []string
	WorkDir         string
}

// Verify is the gating outcome.
type Verify struct {
	BuildOK          bool
	TestsOK          bool
	BaselineGoodput  float64
	BaselineP99MS    float64
	EdgePoint        float64
	Accepted         bool
	RejectReason     string
}

// Apply returns an error if the patch cannot be applied or touches too many files.
func Apply(ctx context.Context, f Fix) error {
	if len(f.Patch) == 0 {
		return errors.New("fixer: empty patch")
	}
	if touched := countTouchedFiles(f.Patch); touched > 3 {
		return fmt.Errorf("fixer: patch touches %d files (limit 3)", touched)
	}
	if f.TargetWorktree == "" {
		return errors.New("fixer: worktree required")
	}
	// Write patch to a temp file in the worktree then git apply.
	tmp := filepath.Join(f.TargetWorktree, ".redline-fix.patch")
	if err := os.WriteFile(tmp, f.Patch, 0o644); err != nil {
		return err
	}
	defer os.Remove(tmp)
	cmd := exec.CommandContext(ctx, "git", "apply", "--whitespace=fix", ".redline-fix.patch")
	cmd.Dir = f.TargetWorktree
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git apply failed: %w: %s", err, buf.String())
	}
	return nil
}

// Build runs the target's build command.
func Build(ctx context.Context, f Fix) error {
	if len(f.BuildCmd) == 0 {
		return nil
	}
	cmd := exec.CommandContext(ctx, f.BuildCmd[0], f.BuildCmd[1:]...)
	cmd.Dir = f.TargetWorktree
	cmd.Env = os.Environ()
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("build failed: %w: %s", err, buf.String())
	}
	return nil
}

// countTouchedFiles counts "+++ b/" headers in the patch.
func countTouchedFiles(patch []byte) int {
	n := 0
	for _, line := range strings.Split(string(patch), "\n") {
		if strings.HasPrefix(line, "+++ b/") || strings.HasPrefix(line, "+++ a/") {
			n++
		}
	}
	return n
}

// Accept returns whether fix criteria are met: bad verdict 0 of 3, baseline
// goodput within 2%, baseline p99 within 10%, edge moved toward harsher by at
// least one step.
func Accept(before, after Verify, badObservations int, badRepeats int) (Verify, error) {
	out := after
	if badObservations != 0 {
		out.Accepted = false
		out.RejectReason = fmt.Sprintf("bad verdict still in %d of %d repeats", badObservations, badRepeats)
		return out, nil
	}
	if gRel := rel(after.BaselineGoodput, before.BaselineGoodput); gRel > 0.02 {
		out.Accepted = false
		out.RejectReason = fmt.Sprintf("baseline goodput regressed by %.1f%%", gRel*100)
		return out, nil
	}
	if pRel := rel(after.BaselineP99MS, before.BaselineP99MS); pRel > 0.10 {
		out.Accepted = false
		out.RejectReason = fmt.Sprintf("baseline p99 regressed by %.1f%%", pRel*100)
		return out, nil
	}
	if after.EdgePoint <= before.EdgePoint {
		out.Accepted = false
		out.RejectReason = fmt.Sprintf("edge did not move: before=%.3f after=%.3f", before.EdgePoint, after.EdgePoint)
		return out, nil
	}
	out.Accepted = true
	return out, nil
}

func rel(after, before float64) float64 {
	if before == 0 {
		if after == 0 {
			return 0
		}
		return 1
	}
	diff := before - after
	if diff < 0 {
		diff = -diff
	}
	return diff / before
}

// WaitForBuild polls a condition; used by callers that do out-of-band builds.
// Deprecated-shaped helper kept simple so tests remain readable.
func WaitForBuild(ctx context.Context, done <-chan error, timeout time.Duration) error {
	select {
	case err := <-done:
		return err
	case <-time.After(timeout):
		return context.DeadlineExceeded
	}
}
