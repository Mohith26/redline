package orch

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Mohith26/redline/internal/store"
)

func newStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func newInv(t *testing.T, s *store.Store, id string) {
	t.Helper()
	if err := s.CreateInvestigation(context.Background(), store.Investigation{
		ID: id, TargetJSON: "{}", Profile: "fast", Seed: 1, BudgetJSON: "{}",
		State: string(StateIntake), CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLinearProgression(t *testing.T) {
	s := newStore(t)
	newInv(t, s, "inv_x")
	o := &Orchestrator{Store: s, Holder: "orch-A"}
	// With no step handlers each state advances trivially.
	final, err := o.RunToDone(context.Background(), "inv_x", 50)
	if err != nil {
		t.Fatal(err)
	}
	if final != StateDone {
		t.Fatalf("final=%s want DONE", final)
	}
}

func TestStepHandlerCalledOnce(t *testing.T) {
	s := newStore(t)
	newInv(t, s, "inv_y")
	calls := 0
	o := &Orchestrator{Store: s, Holder: "orch-A", Steps: map[State]StepFn{
		StateBuild: func(ctx context.Context, invID string) error { calls++; return nil },
	}}
	// First pass runs BUILD.
	cur, err := o.Resume(context.Background(), "inv_y")
	if err != nil {
		t.Fatal(err)
	}
	for cur != StateDone && cur != StateFailed {
		cur, err = o.RunOnce(context.Background(), "inv_y")
		if err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("BUILD handler called %d times, want 1", calls)
	}

	// Resume a second time: the same investigation is DONE, handler not re-run.
	calls = 0
	o2 := &Orchestrator{Store: s, Holder: "orch-B", Steps: o.Steps}
	cur, _ = o2.Resume(context.Background(), "inv_y")
	if cur != StateDone {
		t.Fatalf("expected DONE on resume, got %s", cur)
	}
	if calls != 0 {
		t.Fatalf("handler re-run on resume: calls=%d", calls)
	}
}

// Simulates a crash in the middle of BUILD and a fresh process resuming.
// The completion event for BUILD was never logged, so a new process re-runs
// BUILD exactly once and completes the investigation.
func TestResumeAfterCrashReRunsIncompleteStep(t *testing.T) {
	s := newStore(t)
	newInv(t, s, "inv_z")
	buildCalls := 0
	buildFn := func(ctx context.Context, invID string) error { buildCalls++; return nil }
	o1 := &Orchestrator{Store: s, Holder: "orch-A", Steps: map[State]StepFn{
		StateBuild: func(ctx context.Context, invID string) error {
			buildFn(ctx, invID)
			// Simulate a crash BEFORE we return: we return an injected error
			// so that no "complete" event gets logged for this step.
			return errors.New("simulated crash during BUILD")
		},
	}}
	_, err := o1.RunToDone(context.Background(), "inv_z", 50)
	if err == nil {
		t.Fatal("expected failure on crashing BUILD")
	}
	if buildCalls != 1 {
		t.Fatalf("expected first attempt to call BUILD once, got %d", buildCalls)
	}

	// Repair: reset state to BUILD (as a human or launcher might do after
	// inspecting failure), then resume with a working handler.
	if err := s.UpdateState(context.Background(), "inv_z", string(StateBuild)); err != nil {
		t.Fatal(err)
	}
	o2 := &Orchestrator{Store: s, Holder: "orch-B", Steps: map[State]StepFn{StateBuild: buildFn}}
	final, err := o2.RunToDone(context.Background(), "inv_z", 50)
	if err != nil {
		t.Fatal(err)
	}
	if final != StateDone {
		t.Fatalf("final=%s want DONE", final)
	}
	if buildCalls != 2 {
		t.Fatalf("expected re-run to call BUILD again, total=%d (want 2)", buildCalls)
	}
}

func TestStepID(t *testing.T) {
	got := StepID("inv_x", StateBuild, 0)
	if got != "inv_x/BUILD/0" {
		t.Fatalf("got %s", got)
	}
}

func TestStateValidation(t *testing.T) {
	if !StateIntake.Valid() {
		t.Fatal("INTAKE should be valid")
	}
	if State("NOPE").Valid() {
		t.Fatal("NOPE should not be valid")
	}
	if StateIntake.Next() != StateBuild {
		t.Fatal("INTAKE->BUILD")
	}
	if StateReport.Next() != StateDone {
		t.Fatal("REPORT->DONE")
	}
	if StateDone.Next() != StateDone {
		t.Fatal("DONE idempotent")
	}
}
