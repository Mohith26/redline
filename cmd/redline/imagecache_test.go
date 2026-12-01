package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestContextHashTracksContentAndArgs(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644)
	b := composeBuild{Context: dir, Dockerfile: "Dockerfile", Args: map[string]string{"SVC": "a"}}
	h1, err := contextHash(b)
	if err != nil {
		t.Fatal(err)
	}
	if h2, _ := contextHash(b); h2 != h1 {
		t.Fatal("hash not stable")
	}
	b2 := b
	b2.Args = map[string]string{"SVC": "b"}
	if h, _ := contextHash(b2); h == h1 {
		t.Fatal("build args must change the hash")
	}
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main // fixed\n"), 0o644)
	if h, _ := contextHash(b); h == h1 {
		t.Fatal("a code change (FIX) must change the hash")
	}
	os.MkdirAll(filepath.Join(dir, ".git"), 0o755)
	os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("x"), 0o644)
	h3, _ := contextHash(b)
	os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("y"), 0o644)
	if h4, _ := contextHash(b); h4 != h3 {
		t.Fatal(".git must not affect the hash")
	}
	if tag := cachedImageTag("Api_1", "abc"); tag != "rl-img-api_1-abc" {
		t.Fatalf("tag %s", tag)
	}
}

func TestPrepareImageCacheOverride(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not on PATH")
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  api:\n    build: .\n    ports: [\"8080\"]\n  cache:\n    image: redis:7-alpine\n"), 0o644)
	rc := &runCtx{invID: "inv_ic", projectName: "rl-inv_ic", runsDir: t.TempDir(), composeFile: filepath.Join(dir, "compose.yaml"),
		target: targetYAML{Entry: "api", Port: 8080, Replicas: 1}}
	ov, err := rc.writeSingleOverride()
	if err != nil {
		t.Fatal(err)
	}
	rc.composeOverride = ov
	tb, err := rc.prepareImageCache(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(tb) != 1 || tb[0] != "api" {
		t.Fatalf("toBuild=%v", tb)
	}
	b, _ := os.ReadFile(rc.imageOverridePath())
	if !strings.Contains(string(b), "image: rl-img-api-") || strings.Contains(string(b), "cache:") || !strings.Contains(string(b), "redline.managed") {
		t.Fatalf("override:\n%s", b)
	}
	args := strings.Join(rc.composeArgs("build"), " ")
	if !strings.HasSuffix(args, "build api") || !strings.Contains(args, "compose.images.yaml") {
		t.Fatalf("build args: %s", args)
	}
}
