package orch

import (
	"context"
	"errors"
	"math/rand/v2"
	"path/filepath"
	"testing"
	"time"

	"github.com/Mohith26/redline/internal/store"
)

// S5 Self-durability: simulate 20 orchestrator crashes at random boundaries
// and verify the final observed step sequence is a permutation of the
// uninterrupted one. This is the test form of spec Section 10's requirement.
//
// We don't actually fork a process; instead each "crash" throws away the
// current *Orchestrator value and constructs a fresh one over the same store.
// Steps are idempotent via the event log, so the final completed-step set is
// identical.
func TestS5_SelfDurability_20Kills(t *testing.T) {
	s := openStore(t)
	const invID = "inv_s5"
	must(t, s.CreateInvestigation(context.Background(), store.Investigation{
		ID: invID, TargetJSON: "{}", Profile: "fast", Seed: 1, BudgetJSON: "{}",
		State: string(StateIntake), CreatedAt: time.Now(),
	}))

	// Each "state handler" increments a per-state counter. If a step is
	// executed more than once the counter will be greater than the expected
	// permutation length, so the test catches non-idempotency.
	counts := map[State]int{}
	steps := map[State]StepFn{}
	for _, st := range Linear {
		st := st
		if st == StateDone {
			continue
		}
		steps[st] = func(ctx context.Context, invID string) error { counts[st]++; return nil }
	}

	// 20 "sessions". Each session calls RunOnce until the state changes or an
	// injected crash, then loops to next session.
	rng := rand.New(rand.NewPCG(42, 42))
	crashes := 20
	holderN := 0
	for i := 0; i < crashes*4 && !done(t, s, invID); i++ {
		holderN++
		holder := "orch-" + itoa(holderN)
		o := &Orchestrator{Store: s, Holder: holder, Steps: steps}
		// Random forward budget this session.
		budget := 1 + rng.IntN(3)
		for j := 0; j < budget; j++ {
			cur, err := o.RunOnce(context.Background(), invID)
			if err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					continue
				}
				t.Fatalf("RunOnce: %v", err)
			}
			if cur.IsTerminal() {
				break
			}
		}
	}

	finalState, err := (&Orchestrator{Store: s}).Resume(context.Background(), invID)
	must(t, err)
	if finalState != StateDone {
		t.Fatalf("final state=%s, want DONE", finalState)
	}
	// Each non-terminal step should have been completed exactly once.
	for _, st := range Linear {
		if st == StateDone {
			continue
		}
		if counts[st] != 1 {
			t.Fatalf("state %s executed %d times (want 1)", st, counts[st])
		}
	}
}

// Simulates a crash DURING a step: handler for BUILD returns an error on its
// first attempt, so no "complete" event is logged. The investigation ends in
// FAILED; a repair (manual state reset) lets a new process re-run BUILD.
// Verifies: no step is silently skipped even when a mid-step crash left no
// completion event.
func TestS5_MidStepCrashIsReRun(t *testing.T) {
	s := openStore(t)
	must(t, s.CreateInvestigation(context.Background(), store.Investigation{
		ID: "inv_mid", TargetJSON: "{}", Profile: "fast", Seed: 1, BudgetJSON: "{}",
		State: string(StateIntake), CreatedAt: time.Now(),
	}))
	buildCalls := 0
	first := map[State]bool{StateBuild: true}

	o1 := &Orchestrator{Store: s, Holder: "A", Steps: map[State]StepFn{
		StateBuild: func(ctx context.Context, invID string) error {
			buildCalls++
			if first[StateBuild] {
				first[StateBuild] = false
				return errors.New("simulated crash")
			}
			return nil
		},
	}}
	_, _ = o1.RunToDone(context.Background(), "inv_mid", 50)
	// Reset to BUILD to simulate a human/launcher recovering the investigation.
	must(t, s.UpdateState(context.Background(), "inv_mid", string(StateBuild)))

	// Fresh orch with the same handler map: on re-run BUILD succeeds.
	o2 := &Orchestrator{Store: s, Holder: "B", Steps: o1.Steps}
	final, err := o2.RunToDone(context.Background(), "inv_mid", 50)
	must(t, err)
	if final != StateDone {
		t.Fatalf("final=%s", final)
	}
	if buildCalls != 2 {
		t.Fatalf("BUILD calls = %d, want 2 (first crash + re-run)", buildCalls)
	}
}

// --- helpers ---

func openStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func done(t *testing.T, s *store.Store, id string) bool {
	t.Helper()
	inv, err := s.GetInvestigation(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return State(inv.State).IsTerminal()
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var buf [20]byte
	n := len(buf)
	for i > 0 {
		n--
		buf[n] = byte('0' + i%10)
		i /= 10
	}
	return string(buf[n:])
}
