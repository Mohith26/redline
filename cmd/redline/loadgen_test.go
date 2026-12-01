package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The image's source list must cover every in-module package rl-load
// imports, or the content tag would miss changes.
func TestLoadImageSourcesCoverDeps(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "../rl-load").Output()
	if err != nil {
		t.Skipf("go list: %v", err)
	}
	have := map[string]bool{}
	for _, s := range loadImageSources {
		have[s] = true
	}
	for _, p := range strings.Fields(string(out)) {
		if rel, ok := strings.CutPrefix(p, "github.com/Mohith26/redline/"); ok && !have[rel] {
			t.Errorf("rl-load depends on %s, missing from loadImageSources", rel)
		}
	}
}

func TestLoadImageTagStable(t *testing.T) {
	root, _ := filepath.Abs("../..")
	a, files, err := loadImageTag(root)
	if err != nil {
		t.Fatal(err)
	}
	b, _, _ := loadImageTag(root)
	if a != b || !strings.HasPrefix(a, loadImageRepo+":") || len(a) != len(loadImageRepo)+13 {
		t.Fatalf("tag %q %q", a, b)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			t.Fatalf("test file in image inputs: %s", f)
		}
	}
}

func TestLoadArgsAndGeneratorPath(t *testing.T) {
	rc := &runCtx{target: targetYAML{Traffic: targetTraffic{SLOMS: 500, Mix: []targetTrafficRoute{{Method: "GET", Path: "/x", Weight: 1}}}}}
	args := strings.Join(rc.loadArgs("http://rl-lb:8080", 100, 30, genConfig{RetryMax: 3, RetryBackoff: "none", RetryTimeoutMS: 1000}, 7, "/out/a.jsonl", "/out/a.rec", "0.0.0.0:7071"), " ")
	for _, w := range []string{"--target http://rl-lb:8080", "--rate 100.00", "--duration 30s", "--retry-max 3", "--agg-json /out/a.jsonl", "--record-log /out/a.rec", "--control 0.0.0.0:7071", "--mix"} {
		if !strings.Contains(args, w) {
			t.Errorf("missing %q in %s", w, args)
		}
	}
	if generatorRecordPath("/r/trials/001-trigger-a.jsonl") != "/r/trials/001-trigger-a.generator.json" {
		t.Fatal("record path")
	}
}
