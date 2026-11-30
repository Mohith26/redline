package fixer

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestApplyTooManyFiles(t *testing.T) {
	patch := []byte(`--- a/a.go
+++ b/a.go
@@
+x
--- a/b.go
+++ b/b.go
@@
+y
--- a/c.go
+++ b/c.go
@@
+z
--- a/d.go
+++ b/d.go
@@
+w
`)
	err := Apply(context.Background(), Fix{TargetWorktree: "/tmp/nope", Patch: patch})
	if err == nil || !strings.Contains(err.Error(), "4 files") {
		t.Fatalf("expected limit violation, got %v", err)
	}
}

func TestApplyAndBuild(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		c := exec.Command(args[0], args[1:]...)
		c.Dir = dir
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	run("git", "init")
	run("git", "config", "user.email", "test@example.com")
	run("git", "config", "user.name", "test")
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o644)
	run("git", "add", "a.txt")
	run("git", "commit", "-m", "init")

	patch := []byte(`diff --git a/a.txt b/a.txt
--- a/a.txt
+++ b/a.txt
@@ -1 +1 @@
-hello
+world
`)
	if err := Apply(context.Background(), Fix{TargetWorktree: dir, Patch: patch}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "a.txt"))
	if string(b) != "world\n" { t.Fatalf("got %q", b) }
}

func TestAccept(t *testing.T) {
	before := Verify{BaselineGoodput: 1.0, BaselineP99MS: 100, EdgePoint: 1.4}
	after := Verify{BaselineGoodput: 1.0, BaselineP99MS: 100, EdgePoint: 2.0}
	out, err := Accept(before, after, 0, 3)
	if err != nil { t.Fatal(err) }
	if !out.Accepted { t.Fatal("expected accepted") }
}

func TestRejectOnBaselineRegression(t *testing.T) {
	before := Verify{BaselineGoodput: 1.0, BaselineP99MS: 100, EdgePoint: 1.4}
	after := Verify{BaselineGoodput: 0.90, BaselineP99MS: 100, EdgePoint: 2.0}
	out, _ := Accept(before, after, 0, 3)
	if out.Accepted { t.Fatal("should reject on 10% goodput drop") }
}

func TestRejectOnEdgeNoMove(t *testing.T) {
	before := Verify{BaselineGoodput: 1.0, BaselineP99MS: 100, EdgePoint: 1.4}
	after := Verify{BaselineGoodput: 1.0, BaselineP99MS: 100, EdgePoint: 1.4}
	out, _ := Accept(before, after, 0, 3)
	if out.Accepted { t.Fatal("should reject on no edge move") }
}

func TestRejectOnStillBad(t *testing.T) {
	before := Verify{BaselineGoodput: 1.0, BaselineP99MS: 100, EdgePoint: 1.4}
	after := Verify{BaselineGoodput: 1.0, BaselineP99MS: 100, EdgePoint: 2.0}
	out, _ := Accept(before, after, 1, 3)
	if out.Accepted { t.Fatal("should reject if 1/3 still bad") }
}
