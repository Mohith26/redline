package judge

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRepoJudgeYAMLMatchesSpecDefaults(t *testing.T) {
	p := FindConfig(".")
	if p == "" {
		t.Fatal("configs/judge.yaml not found")
	}
	th, err := LoadThresholds(p)
	if err != nil {
		t.Fatal(err)
	}
	if th != DefaultThresholds() {
		t.Fatalf("configs/judge.yaml drifted from Section 8.2 defaults: %+v", th)
	}
}

func TestLoadThresholdsRejectsUnknownKey(t *testing.T) {
	p := filepath.Join(t.TempDir(), "judge.yaml")
	os.WriteFile(p, []byte("stable_fraction: 0.5\n"), 0o644)
	if _, err := LoadThresholds(p); err == nil {
		t.Fatal("expected error for unknown key")
	}
}
