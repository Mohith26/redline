package orch

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Mohith26/redline/internal/store"
)

// TestLongStepKeepsLease: a step running 5x the TTL keeps its lease through
// renewals, so a second process cannot take over; with renewals disabled the
// second process does take over and the first one stops with ErrLeaseLost
// without committing the step.
func TestLongStepKeepsLease(t *testing.T) {
	for _, tc := range []struct {
		name     string
		renew    time.Duration
		wantLost bool
	}{{"renewed", 100 * time.Millisecond, false}, {"no_renewal_control", time.Hour, true}} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			newInv(t, s, "inv_long")
			started := make(chan struct{})
			release := make(chan struct{})
			a := &Orchestrator{Store: s, Holder: "A", LeaseTTL: 300 * time.Millisecond, RenewEvery: tc.renew,
				Steps: map[State]StepFn{StateBuild: func(ctx context.Context, _ string) error {
					close(started)
					select {
					case <-release:
					case <-ctx.Done():
						return ctx.Err()
					}
					return nil
				}}}
			resA := make(chan error, 1)
			go func() { _, err := a.RunToDone(context.Background(), "inv_long", 50); resA <- err }()
			<-started
			b := &Orchestrator{Store: s, Holder: "B", LeaseTTL: 300 * time.Millisecond, RenewEvery: 100 * time.Millisecond}
			tookOver := false
			deadline := time.Now().Add(1500 * time.Millisecond)
			for time.Now().Before(deadline) {
				_, err := b.Store.AcquireLease(context.Background(), "inv_long", "B", 300*time.Millisecond)
				if err == nil {
					tookOver = true
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			close(release)
			errA := <-resA
			if tc.wantLost {
				if !tookOver {
					t.Fatal("control: without renewal B should take over after the TTL")
				}
				if !errors.Is(errA, ErrLeaseLost) {
					t.Fatalf("A should report ErrLeaseLost, got %v", errA)
				}
				if ok, _ := s.HasCompletedStep(context.Background(), "inv_long", StepID("inv_long", StateBuild, 1)); ok {
					t.Fatal("A committed BUILD after losing its lease")
				}
				return
			}
			if tookOver {
				t.Fatal("B took over while A was renewing its lease during a long step")
			}
			if errA != nil {
				t.Fatalf("A: %v", errA)
			}
		})
	}
}

// TestTakeoverAfterExpiry: a process that died holding the lease blocks a
// new process until the lease expires; then the new process resumes from the
// last completed step without redoing earlier ones.
func TestTakeoverAfterExpiry(t *testing.T) {
	s := newStore(t)
	newInv(t, s, "inv_to")
	calls := map[State]int{}
	steps := map[State]StepFn{}
	for _, st := range Linear[:len(Linear)-1] {
		st := st
		steps[st] = func(ctx context.Context, _ string) error { calls[st]++; return nil }
	}
	// First process completes three steps, then "dies" holding a fresh lease.
	a := &Orchestrator{Store: s, Holder: "dead", Steps: steps}
	for i := 0; i < 3; i++ {
		if _, err := a.RunOnce(context.Background(), "inv_to"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AcquireLease(context.Background(), "inv_to", "dead", 600*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	b := &Orchestrator{Store: s, Holder: "B", Steps: steps, LeaseTTL: time.Second, RenewEvery: 200 * time.Millisecond, AcquirePoll: 50 * time.Millisecond}
	short, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	_, err := b.RunToDone(short, "inv_to", 50)
	cancel()
	if !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("before expiry: want ErrLeaseHeld, got %v", err)
	}
	if _, err := b.RunOnce(context.Background(), "inv_to"); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("RunOnce before expiry: want ErrLeaseHeld, got %v", err)
	}
	start := time.Now()
	final, err := b.RunToDone(context.Background(), "inv_to", 50)
	if err != nil || final != StateDone {
		t.Fatalf("takeover: %v %v", final, err)
	}
	t.Logf("took over after %v", time.Since(start))
	for _, st := range Linear[:len(Linear)-1] {
		if calls[st] != 1 {
			t.Fatalf("%s ran %d times", st, calls[st])
		}
	}
}

// TestDeterministicStepIDs: ids are <inv>/<state>/<n>, n counts completed
// visits, and an incomplete visit keeps its id and is flagged for adoption.
func TestDeterministicStepIDs(t *testing.T) {
	s := newStore(t)
	newInv(t, s, "inv_ids")
	var seen []StepInfo
	fail := true
	steps := map[State]StepFn{}
	for _, st := range Linear[:len(Linear)-1] {
		st := st
		steps[st] = func(ctx context.Context, _ string) error {
			si, _ := StepInfoFrom(ctx)
			seen = append(seen, si)
			if st == StateMap && fail {
				fail = false
				return errors.New("boom")
			}
			return nil
		}
	}
	var adopted []string
	o := &Orchestrator{Store: s, Holder: "A", Steps: steps, OnAdopt: func(ctx context.Context, _ string, si StepInfo) error {
		adopted = append(adopted, si.ID)
		return nil
	}}
	o.RunToDone(context.Background(), "inv_ids", 50)
	must(t, s.UpdateState(context.Background(), "inv_ids", string(StateMap)))
	if final, err := o.RunToDone(context.Background(), "inv_ids", 50); err != nil || final != StateDone {
		t.Fatalf("%v %v", final, err)
	}
	// Revisit TEST: the second visit is /2.
	must(t, s.UpdateState(context.Background(), "inv_ids", string(StateTest)))
	o.RunToDone(context.Background(), "inv_ids", 50)
	var ids []string
	for _, si := range seen {
		ids = append(ids, si.ID)
	}
	got := strings.Join(ids, ",")
	for _, want := range []string{"inv_ids/INTAKE/1", "inv_ids/MAP/1,inv_ids/MAP/1", "inv_ids/REPORT/1", "inv_ids/TEST/2"} {
		if !strings.Contains(got, want) {
			t.Errorf("ids missing %q: %s", want, got)
		}
	}
	if len(adopted) != 1 || adopted[0] != "inv_ids/MAP/1" {
		t.Fatalf("adoptions=%v, want [inv_ids/MAP/1]", adopted)
	}
}

// ---- real-process S5: SIGKILL the orchestrator 20 times, including mid-step.

const childEnv = "RL_ORCH_CHILD_DB"

// TestHelperOrchChild is the child process body; it only runs when the
// parent sets RL_ORCH_CHILD_DB.
func TestHelperOrchChild(t *testing.T) {
	db := os.Getenv(childEnv)
	if db == "" {
		t.Skip("helper process")
	}
	inv := os.Getenv("RL_ORCH_CHILD_INV")
	s, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sideLog := db + ".side"
	appendLine := func(line string) {
		f, _ := os.OpenFile(sideLog, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		fmt.Fprintln(f, line)
		f.Close()
	}
	steps := map[State]StepFn{}
	for i, st := range Linear[:len(Linear)-1] {
		d := time.Duration(40+(i*37)%90) * time.Millisecond
		steps[st] = func(ctx context.Context, _ string) error {
			si, _ := StepInfoFrom(ctx)
			appendLine("begin " + si.ID)
			select {
			case <-time.After(d):
			case <-ctx.Done():
				return ctx.Err()
			}
			appendLine("end " + si.ID)
			return nil
		}
	}
	o := &Orchestrator{Store: s, Holder: fmt.Sprintf("orch-%d", os.Getpid()), Steps: steps,
		LeaseTTL: 400 * time.Millisecond, RenewEvery: 100 * time.Millisecond, AcquirePoll: 50 * time.Millisecond,
		OnAdopt: func(ctx context.Context, _ string, si StepInfo) error { appendLine("adopt " + si.ID); return nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if final, err := o.RunToDone(ctx, inv, 50); err != nil || final != StateDone {
		t.Fatalf("child: %v %v", final, err)
	}
}

func completedIDs(t *testing.T, db, inv string) []string {
	t.Helper()
	s, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	evs, err := s.ListEvents(context.Background(), inv)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range evs {
		if e.Kind == "complete" {
			out = append(out, strings.TrimPrefix(e.StepID, inv+"/"))
		}
	}
	sort.Strings(out)
	return out
}

func runChild(t *testing.T, db, inv string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperOrchChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), childEnv+"="+db, "RL_ORCH_CHILD_INV="+inv)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd
}

func TestS5_ProcessKills20(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns 22 processes")
	}
	dir := t.TempDir()
	mk := func(name, inv string) string {
		db := filepath.Join(dir, name)
		s, err := store.Open(db)
		if err != nil {
			t.Fatal(err)
		}
		must(t, s.CreateInvestigation(context.Background(), store.Investigation{ID: inv, TargetJSON: "{}", Profile: "fast", Seed: 1, BudgetJSON: "{}", State: string(StateIntake), CreatedAt: time.Now()}))
		s.Close()
		return db
	}
	// Uninterrupted reference run.
	refDB := mk("ref.db", "inv_s5p")
	if err := runChild(t, refDB, "inv_s5p").Wait(); err != nil {
		t.Fatalf("reference child: %v", err)
	}
	want := completedIDs(t, refDB, "inv_s5p")

	db := mk("killed.db", "inv_s5p")
	rng := rand.New(rand.NewPCG(5, 5))
	var kills atomic.Int32
	for k := 0; k < 20; k++ {
		c := runChild(t, db, "inv_s5p")
		// Children wait up to one TTL to take over the dead holder's lease,
		// then run steps of 40-130 ms; kill times land both mid-step and
		// between steps.
		time.Sleep(time.Duration(150+rng.IntN(600)) * time.Millisecond)
		c.Process.Signal(syscall.SIGKILL)
		c.Wait()
		kills.Add(1)
	}
	if err := runChild(t, db, "inv_s5p").Wait(); err != nil {
		t.Fatalf("final child: %v", err)
	}
	got := completedIDs(t, db, "inv_s5p")
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("completed steps after %d kills differ from the uninterrupted run:\n got %v\nwant %v", kills.Load(), got, want)
	}
	side, _ := os.ReadFile(db + ".side")
	adopts := strings.Count(string(side), "adopt ")
	midStep := 0
	begun := map[string]int{}
	for _, l := range strings.Split(string(side), "\n") {
		if strings.HasPrefix(l, "begin ") {
			begun[strings.TrimPrefix(l, "begin ")]++
		}
	}
	for _, n := range begun {
		if n > 1 {
			midStep++
		}
	}
	t.Logf("kills=%d completed=%d adoptions=%d steps_restarted_after_mid_step_kill=%d", kills.Load(), len(got), adopts, midStep)
	if adopts == 0 || midStep == 0 {
		t.Fatalf("no kill landed mid-step (adoptions=%d); the test did not exercise mid-step crashes", adopts)
	}
}
