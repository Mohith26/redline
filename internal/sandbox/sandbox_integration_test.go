//go:build integration

package sandbox

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"
)

func newInvID(prefix string) string {
	return fmt.Sprintf("it%s%d", prefix, rand.Int63())
}

func TestSandboxCreateLaunchReap(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	img := EnsureEchoImage(t)
	invID := newInvID("basic")
	sb := New(invID)
	t.Cleanup(func() { ReapOrFail(t, context.Background(), invID) })

	if err := sb.Create(ctx); err != nil {
		t.Fatal(err)
	}
	c, err := sb.LaunchAndWait(ctx, LaunchSpec{
		Name:  "echo1",
		Image: img,
		Env:   []string{"ECHO_NAME=one", "ECHO_ADDR=:8080"},
		Readiness: ReadinessCheck{Mode: "http", HTTPPath: "/healthz", Port: 8080, Timeout: 20 * time.Second},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(c.Name, NamePrefix) {
		t.Fatalf("container name %q missing prefix", c.Name)
	}

	// Reap and verify everything with our label is gone.
	if _, err := Reap(context.Background(), invID); err != nil {
		t.Fatalf("reap: %v", err)
	}
	ids, err := labeledIDs(context.Background(), "container", LabelInvestigation+"="+invID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 0 {
		t.Fatalf("containers remain after reap: %v", ids)
	}
	nets, err := labeledIDs(context.Background(), "network", LabelInvestigation+"="+invID)
	if err != nil {
		t.Fatal(err)
	}
	if len(nets) != 0 {
		t.Fatalf("networks remain after reap: %v", nets)
	}
}

// TestReaperOnlyTouchesLabeled creates one container owned by Redline and one
// alpine sleep container with NO investigation label; verifies the reaper
// removes only the labeled one.
func TestReaperOnlyTouchesLabeled(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	invID := newInvID("reaper")
	t.Cleanup(func() { ReapOrFail(t, context.Background(), invID) })

	img := EnsureEchoImage(t)
	sb := New(invID)
	if err := sb.Create(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.LaunchAndWait(ctx, LaunchSpec{
		Name:      "owned",
		Image:     img,
		Readiness: ReadinessCheck{Mode: "tcp", Port: 8080, Timeout: 20 * time.Second},
	}); err != nil {
		t.Fatal(err)
	}
	// Launch an unlabeled container we must NOT touch.
	out, err := runDocker(ctx, 0, "run", "-d", "--name", "redlineW1-foreign-"+invID, "--rm",
		"alpine:3.22", "sleep", "60",
	)
	if err != nil {
		t.Fatal(err)
	}
	foreignID := strings.TrimSpace(out)
	t.Cleanup(func() { _, _ = runDocker(context.Background(), 0, "rm", "-f", foreignID) })

	if _, err := Reap(context.Background(), invID); err != nil {
		t.Fatalf("reap: %v", err)
	}
	// Foreign must still be present.
	out, err = runDocker(context.Background(), 0, "inspect", "--format", "{{.State.Running}}", foreignID)
	if err != nil {
		t.Fatalf("foreign container gone after reap: %v", err)
	}
	if strings.TrimSpace(out) != "true" {
		t.Fatalf("foreign container state=%q, expected true", strings.TrimSpace(out))
	}
}
