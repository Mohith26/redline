package main

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestDesignThresholdsMatchJudgeConfig keeps docs/DESIGN.md honest about the
// judge: every key in configs/judge.yaml must be declared in DESIGN.md as
// `judge.<key>=<value>` with the same value, and the verdict table must show
// that value next to the key.
func TestDesignThresholdsMatchJudgeConfig(t *testing.T) {
	root := filepath.Join("..", "..")
	cfg := map[string]float64{}
	f, err := os.Open(filepath.Join(root, "configs", "judge.yaml"))
	if err != nil {
		t.Skipf("no configs/judge.yaml: %v", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		x, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			t.Fatalf("judge.yaml %s: %v", k, err)
		}
		cfg[strings.TrimSpace(k)] = x
	}
	if len(cfg) == 0 {
		t.Fatal("configs/judge.yaml has no keys")
	}
	b, err := os.ReadFile(filepath.Join(root, "docs", "DESIGN.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	declared := map[string]float64{}
	for _, m := range inputsRE.FindAllStringSubmatch(doc, -1) {
		for _, part := range strings.Split(m[1], ",") {
			k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
			if !ok || !strings.HasPrefix(k, "judge.") {
				continue
			}
			x, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil {
				t.Fatalf("DESIGN.md input %s: %v", k, err)
			}
			declared[strings.TrimPrefix(k, "judge.")] = x
		}
	}
	for k, want := range cfg {
		got, ok := declared[k]
		if !ok {
			t.Errorf("DESIGN.md does not declare judge.%s", k)
			continue
		}
		if got != want {
			t.Errorf("DESIGN.md says judge.%s=%v, configs/judge.yaml says %v", k, got, want)
		}
		row := "| `" + k + "` | " + strconv.FormatFloat(want, 'f', -1, 64) + " |"
		if !strings.Contains(doc, row) {
			t.Errorf("DESIGN.md verdict table has no row %q", row)
		}
	}
	for k := range declared {
		if _, ok := cfg[k]; !ok {
			t.Errorf("DESIGN.md declares judge.%s, which configs/judge.yaml does not have", k)
		}
	}
}
