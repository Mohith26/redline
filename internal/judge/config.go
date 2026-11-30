package judge

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// LoadThresholds reads configs/judge.yaml (flat "key: number" lines, '#'
// comments). Missing keys keep the spec defaults; unknown keys are an error so
// a typo cannot silently fall back to a default.
func LoadThresholds(path string) (Thresholds, error) {
	th := DefaultThresholds()
	f, err := os.Open(path)
	if err != nil {
		return th, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		n++
		line := sc.Text()
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			return th, fmt.Errorf("%s:%d: expected key: value", path, n)
		}
		x, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return th, fmt.Errorf("%s:%d: %v", path, n, err)
		}
		switch strings.TrimSpace(k) {
		case "stable_frac":
			th.StableFrac = x
		case "collapse_frac":
			th.CollapseFrac = x
		case "collapse_win_s":
			th.CollapseWinS = x
		case "recovery_frac":
			th.RecoveryFrac = x
		case "baseline_cv_max":
			th.BaselineCVMax = x
		case "generator_lag_max":
			th.GeneratorLagMax = x
		case "hysteresis_frac":
			th.HysteresisFrac = x
		default:
			return th, fmt.Errorf("%s:%d: unknown key %q", path, n, k)
		}
	}
	return th, sc.Err()
}

// FindConfig walks up from dir looking for configs/judge.yaml.
func FindConfig(dir string) string {
	d, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	for {
		p := filepath.Join(d, "configs", "judge.yaml")
		if _, err := os.Stat(p); err == nil {
			return p
		}
		parent := filepath.Dir(d)
		if parent == d {
			return ""
		}
		d = parent
	}
}
