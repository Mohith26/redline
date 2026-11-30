package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// RunCell invokes the redline binary against one target with one method and
// collects the resulting Finding (if any) plus timing and token spend.
//
// This is the loop body for a bench run; it is intentionally a thin shell
// around `redline run` so the engine stays the single source of truth for
// what one investigation means.
func RunCell(ctx context.Context, binary, targetPath string, method Method, seed int, timeout time.Duration, runsDir string) (Cell, error) {
	tgt, err := LoadTargets(filepath.Dir(targetPath))
	if err != nil {
		return Cell{}, err
	}
	// Figure out target name from path.
	name := filepath.Base(targetPath)
	var found *Target
	for i := range tgt {
		if tgt[i].Name == name {
			found = &tgt[i]
		}
	}
	_ = found

	cell := Cell{Target: name, Method: method, Seed: seed}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	args := []string{"run", targetPath, "--profile", "fast"}
	switch method {
	case MethodRandom:
		args = append(args, "--method", "random", "--llm", "none")
	case MethodSweep:
		args = append(args, "--method", "sweep", "--llm", "none")
	case MethodSingleAgent:
		args = append(args, "--method", "single_agent", "--llm", "cassette")
	case MethodTeam:
		args = append(args, "--method", "team", "--llm", "cassette")
	}
	args = append(args, "--seed", fmt.Sprintf("%d", seed))
	// Point the child redline at the harness's runsDir so latestFinding()
	// picks up the finding below; without this the child writes to its own
	// default "runs/" and the harness sees empty cells.
	args = append(args, "--runs-dir", runsDir)

	start := time.Now()
	cmd := exec.CommandContext(runCtx, binary, args...)
	cmd.Env = append(os.Environ(), "REDLINE_RUNS_DIR="+runsDir)
	out, err := cmd.CombinedOutput()
	cell.WallS = time.Since(start).Seconds()
	if err != nil {
		if !errors.Is(err, context.DeadlineExceeded) {
			return cell, fmt.Errorf("redline run: %w: %s", err, strings.ReplaceAll(string(out), "\n", " | "))
		}
	}
	// Parse the last finding.json emitted into runsDir.
	findingPath, err := latestFinding(runsDir)
	if err != nil {
		return cell, err
	}
	if findingPath == "" {
		return cell, nil
	}
	b, err := os.ReadFile(findingPath)
	if err != nil {
		return cell, err
	}
	var f struct {
		ID            string `json:"id"`
		Headline      string `json:"headline"`
		HypothesisID  string `json:"hypothesis_id"`
		Confirmations []struct {
			VerdictClass string `json:"verdict_class"`
		} `json:"confirmations"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return cell, err
	}
	cell.Found = len(f.Confirmations) > 0
	if len(f.Confirmations) > 0 {
		cell.ConfirmedClass = f.Confirmations[0].VerdictClass
	}
	cell.HypothesisCitation = f.HypothesisID
	return cell, nil
}

// latestFinding walks runsDir and returns the most recent finding-*.json.
func latestFinding(runsDir string) (string, error) {
	var best string
	var bestTime time.Time
	err := filepath.Walk(runsDir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.IsDir() {
			return nil
		}
		base := filepath.Base(p)
		if !strings.HasPrefix(base, "finding") || !strings.HasSuffix(base, ".json") {
			return nil
		}
		if info.ModTime().After(bestTime) {
			bestTime = info.ModTime()
			best = p
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return best, nil
}
