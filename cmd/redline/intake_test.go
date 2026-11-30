package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadTargetConfigOrderAndDraft(t *testing.T) {
	runs := t.TempDir()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte("services:\n  api:\n    build: .\n    ports:\n      - \"8081:8081\"\n  cache:\n    image: redis:7-alpine\n"), 0o644)
	ty, err := loadTargetConfig(dir, runs)
	if err != nil || ty.Entry != "api" || ty.Port != 8081 || len(ty.Dependencies) != 1 {
		t.Fatalf("draft: %+v %v", ty, err)
	}
	if _, err := os.Stat(filepath.Join(runs, "target.draft.yaml")); err != nil {
		t.Fatal("draft not written to the runs dir")
	}
	os.MkdirAll(filepath.Join(dir, ".redline"), 0o755)
	os.WriteFile(filepath.Join(dir, ".redline", "target.yaml"), []byte("name: x\nentry: cache\nport: 6379\n"), 0o644)
	if ty, err := loadTargetConfig(dir, runs); err != nil || ty.Entry != "cache" {
		t.Fatalf(".redline/target.yaml not preferred: %+v %v", ty, err)
	}
	os.WriteFile(filepath.Join(dir, "target.yaml"), []byte("name: y\nentry: api\nport: 8081\n"), 0o644)
	if ty, err := loadTargetConfig(dir, runs); err != nil || ty.Name != "y" {
		t.Fatalf("target.yaml not first: %+v %v", ty, err)
	}
	// Worktree compose normalization.
	wt := t.TempDir()
	os.WriteFile(filepath.Join(wt, "docker-compose.yml"), []byte("services: {}\n"), 0o644)
	if err := ensureWorktreeCompose(wt, ty); err != nil || !fileExists(filepath.Join(wt, "compose.yaml")) {
		t.Fatalf("rename: %v", err)
	}
	wt2 := t.TempDir()
	os.WriteFile(filepath.Join(wt2, "Dockerfile"), []byte("FROM scratch\n"), 0o644)
	if err := ensureWorktreeCompose(wt2, ty); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(wt2, "compose.yaml"))
	if !strings.Contains(string(b), "api:") || !strings.Contains(string(b), "build: .") {
		t.Fatalf("generated compose: %s", b)
	}
}

func TestCopyDirMakesReadOnlySourceWritable(t *testing.T) {
	src := t.TempDir()
	p := filepath.Join(src, "main.go")
	os.WriteFile(p, []byte("package main\n"), 0o444)
	dst := filepath.Join(t.TempDir(), "wt")
	if err := copyDir(src, dst); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(filepath.Join(dst, "main.go"))
	if st.Mode().Perm()&0o200 == 0 {
		t.Fatalf("worktree file not writable: %v", st.Mode())
	}
}
