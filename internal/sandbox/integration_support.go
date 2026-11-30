//go:build integration

package sandbox

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

// EnsureEchoImage builds bench/targets/echo locally if the image is missing.
// Image tag is redline-echo:test. Integration tests call this once.
func EnsureEchoImage(t *testing.T) string {
	t.Helper()
	tag := "redline-echo:test"
	// Check for presence.
	out, err := exec.Command("docker", "images", "-q", tag).Output()
	if err == nil && strings.TrimSpace(string(out)) != "" {
		return tag
	}
	// Find bench/targets/echo path relative to the module root. The test binary
	// runs from the package directory; walk up until go.mod is found.
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	root, err := cmd.Output()
	if err != nil {
		t.Fatalf("git rev-parse: %v", err)
	}
	ctxDir := strings.TrimSpace(string(root)) + "/bench/targets/echo"
	build := exec.Command("docker", "build", "-t", tag, ctxDir)
	build.Stdout = testWriter{t, "docker-build"}
	build.Stderr = testWriter{t, "docker-build"}
	if err := build.Run(); err != nil {
		t.Fatalf("docker build echo: %v", err)
	}
	return tag
}

type testWriter struct {
	t   *testing.T
	tag string
}

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Logf("[%s] %s", w.tag, strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

// ReapOrFail is a Cleanup helper that reaps an investigation and fails the
// test if the reap returns an error.
func ReapOrFail(t *testing.T, ctx context.Context, invID string) {
	t.Helper()
	if _, err := Reap(ctx, invID); err != nil {
		t.Errorf("reap %s: %v", invID, err)
	}
}
