package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveReplayArg(t *testing.T) {
	runs := t.TempDir()
	d := filepath.Join(runs, "inv_1")
	os.MkdirAll(d, 0o755)
	b := filepath.Join(d, "finding-abc.replay.json.gz")
	os.WriteFile(b, []byte("x"), 0o644)
	for _, arg := range []string{b, "inv_1", "abc", "finding-abc"} {
		got, err := resolveReplayArg(arg, runs)
		if err != nil || got != b {
			t.Errorf("%s -> %q %v", arg, got, err)
		}
	}
	for _, arg := range []string{"inv_2", "../etc", "nope"} {
		if _, err := resolveReplayArg(arg, runs); err == nil {
			t.Errorf("%s should not resolve", arg)
		}
	}
}
