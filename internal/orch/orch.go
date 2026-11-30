package orch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Mohith26/redline/internal/store"
)

// LeaseTTL is the default lease duration (Section 10).
const LeaseTTL = 15 * time.Second

// RenewEvery is the default renewal period (Section 10: every 5 s).
const RenewEvery = 5 * time.Second

// ErrLeaseHeld is returned when another live process holds the lease.
var ErrLeaseHeld = errors.New("lease held by another orchestrator")

// ErrLeaseLost is returned when this process lost its lease mid-run (a
// renewal failed, usually because it stalled past the TTL and another
// process took over). Nothing is written after the loss is detected.
var ErrLeaseLost = errors.New("orchestrator lease lost")

// StepFn executes the side effects of one state transition.
// It is given the investigation id and must be idempotent: the caller logs an
// event once the function returns nil. StepInfoFrom(ctx) gives the step id
// to tag side effects with, and whether an earlier process died mid-step.
type StepFn func(ctx context.Context, invID string) error

// StepInfo describes the step being executed.
type StepInfo struct {
	// ID is "<inv>/<state>/<n>", n = 1 + completed visits of the state.
	ID string
	// Adopting is true when a previous process logged a start for this step
	// id but no completion: its side effects (tagged with ID) may exist and
	// should be adopted or cleaned before redoing the work.
	Adopting bool
}

type stepInfoKey struct{}

// StepInfoFrom returns the StepInfo for the step running under ctx.
func StepInfoFrom(ctx context.Context) (StepInfo, bool) {
	si, ok := ctx.Value(stepInfoKey{}).(StepInfo)
	return si, ok
}

// Orchestrator drives one investigation's state machine.
type Orchestrator struct {
	Store  *store.Store
	Holder string           // unique per process, e.g. "orch-<pid>"
	Steps  map[State]StepFn // handlers for each non-terminal state

	// OnAdopt, if set, runs before a step that an earlier process started
	// but never completed (for example: reap Docker resources labeled with
	// that step id). An error fails the step.
	OnAdopt func(ctx context.Context, invID string, si StepInfo) error

	// LeaseTTL and RenewEvery default to the package constants.
	LeaseTTL   time.Duration
	RenewEvery time.Duration
	// AcquirePoll is how often RunToDone retries a held lease (default 500ms).
	AcquirePoll time.Duration
}

func (o *Orchestrator) ttl() time.Duration {
	if o.LeaseTTL > 0 {
		return o.LeaseTTL
	}
	return LeaseTTL
}

func (o *Orchestrator) renewEvery() time.Duration {
	if o.RenewEvery > 0 {
		return o.RenewEvery
	}
	return RenewEvery
}

// Resume loads the investigation and returns its current state.
func (o *Orchestrator) Resume(ctx context.Context, invID string) (State, error) {
	inv, err := o.Store.GetInvestigation(ctx, invID)
	if err != nil {
		return "", err
	}
	s := State(inv.State)
	if !s.Valid() {
		return "", fmt.Errorf("invalid stored state %q", inv.State)
	}
	return s, nil
}

// acquire takes or renews the lease once.
func (o *Orchestrator) acquire(ctx context.Context, invID string) error {
	if o.Holder == "" {
		return errors.New("orchestrator needs a Holder")
	}
	_, err := o.Store.AcquireLease(ctx, invID, o.Holder, o.ttl())
	if err != nil && strings.HasPrefix(err.Error(), "lease held by") {
		return fmt.Errorf("%w: %v", ErrLeaseHeld, err)
	}
	return err
}

// leaseKeeper renews the lease every RenewEvery until stopped. If a renewal
// fails it records the loss and cancels the step context.
type leaseKeeper struct {
	mu   sync.Mutex
	lost error
	stop chan struct{}
	done chan struct{}
}

func (o *Orchestrator) keepLease(ctx context.Context, invID string, cancel context.CancelFunc) *leaseKeeper {
	k := &leaseKeeper{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(k.done)
		t := time.NewTicker(o.renewEvery())
		defer t.Stop()
		for {
			select {
			case <-k.stop:
				return
			case <-t.C:
				// Renew with a background context so a cancelled step does
				// not look like a lost lease.
				rctx, rc := context.WithTimeout(context.Background(), o.ttl())
				err := o.acquire(rctx, invID)
				rc()
				if err != nil {
					k.mu.Lock()
					k.lost = fmt.Errorf("%w: renewal failed: %v", ErrLeaseLost, err)
					k.mu.Unlock()
					cancel()
					return
				}
			}
		}
	}()
	return k
}

func (k *leaseKeeper) finish() error {
	close(k.stop)
	<-k.done
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.lost
}

// stepID returns the deterministic id of the next visit to state cur:
// "<inv>/<state>/<n>" with n = 1 + completed visits of cur. A visit whose
// process died before completing keeps the same id when re-run.
func (o *Orchestrator) stepID(ctx context.Context, invID string, cur State) (string, bool, error) {
	evs, err := o.Store.ListEvents(ctx, invID)
	if err != nil {
		return "", false, err
	}
	completed := map[string]bool{}
	started := map[string]bool{}
	for _, e := range evs {
		switch e.Kind {
		case "complete":
			completed[e.StepID] = true
		case "start":
			started[e.StepID] = true
		}
	}
	n := 1
	for completed[StepID(invID, cur, n)] {
		n++
	}
	id := StepID(invID, cur, n)
	return id, started[id], nil
}

// RunOnce advances the state machine by one step under the lease. It takes
// the lease if free (or already ours) and returns ErrLeaseHeld if another
// live process holds it. The lease is renewed every RenewEvery while the
// step runs. When RunOnce took the lease itself it releases it on return;
// inside RunToDone the lease is kept across steps.
func (o *Orchestrator) RunOnce(ctx context.Context, invID string) (State, error) {
	cur, err := o.Resume(ctx, invID)
	if err != nil {
		return "", err
	}
	if cur.IsTerminal() {
		return cur, nil
	}
	if err := o.acquire(ctx, invID); err != nil {
		return cur, err
	}
	next, err := o.runStep(ctx, invID, cur)
	if !errors.Is(err, ErrLeaseLost) {
		_ = o.Store.ReleaseLease(context.Background(), invID, o.Holder)
	}
	return next, err
}

// runStep executes state cur; the caller holds the lease.
func (o *Orchestrator) runStep(ctx context.Context, invID string, cur State) (State, error) {
	stepCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	keeper := o.keepLease(stepCtx, invID, cancel)
	next, err := o.runStepLocked(stepCtx, invID, cur, keeper)
	if lost := keeper.finish(); lost != nil {
		return cur, lost
	}
	return next, err
}

func (o *Orchestrator) runStepLocked(ctx context.Context, invID string, cur State, k *leaseKeeper) (State, error) {
	lostErr := func() error {
		k.mu.Lock()
		defer k.mu.Unlock()
		return k.lost
	}
	id, adopting, err := o.stepID(ctx, invID, cur)
	if err != nil {
		return cur, err
	}
	si := StepInfo{ID: id, Adopting: adopting}
	sctx := context.WithValue(ctx, stepInfoKey{}, si)
	_ = o.Store.LogEvent(ctx, store.Event{InvestigationID: invID, StepID: id, State: string(cur), Kind: "start"})
	if adopting {
		_ = o.Store.LogEvent(ctx, store.Event{InvestigationID: invID, StepID: id, State: string(cur), Kind: "adopt", Details: map[string]any{"holder": o.Holder}})
		if o.OnAdopt != nil {
			if err := o.OnAdopt(sctx, invID, si); err != nil {
				return o.fail(ctx, invID, cur, id, fmt.Errorf("adopt %s: %w", id, err), lostErr)
			}
		}
	}
	if fn, ok := o.Steps[cur]; ok && fn != nil {
		if err := fn(sctx, invID); err != nil {
			return o.fail(ctx, invID, cur, id, err, lostErr)
		}
	}
	if l := lostErr(); l != nil {
		return cur, l
	}
	// Confirm we still hold the lease right before committing the step.
	if err := o.acquire(context.Background(), invID); err != nil {
		return cur, fmt.Errorf("%w: %v", ErrLeaseLost, err)
	}
	if err := o.Store.LogEvent(context.Background(), store.Event{InvestigationID: invID, StepID: id, State: string(cur), Kind: "complete"}); err != nil && !errors.Is(err, store.ErrDuplicate) {
		return cur, err
	}
	next := cur.Next()
	if err := o.Store.UpdateState(context.Background(), invID, string(next)); err != nil {
		return cur, err
	}
	return next, nil
}

// fail records a step failure, unless the failure is a consequence of having
// lost the lease (then the new holder owns the investigation).
func (o *Orchestrator) fail(ctx context.Context, invID string, cur State, id string, err error, lost func() error) (State, error) {
	if l := lost(); l != nil {
		return cur, l
	}
	_ = o.Store.LogEvent(context.Background(), store.Event{InvestigationID: invID, StepID: id, State: string(cur), Kind: "fail", Details: map[string]any{"error": err.Error()}})
	_ = o.Store.UpdateState(context.Background(), invID, string(StateFailed))
	return StateFailed, err
}

// RunToDone takes the lease (waiting, polling every AcquirePoll, while a
// live lease is held elsewhere; a dead holder's lease is taken over once it
// expires), keeps it renewed across all steps, and advances until DONE or
// FAILED, resuming from the last completed step. Bounded by maxSteps.
func (o *Orchestrator) RunToDone(ctx context.Context, invID string, maxSteps int) (State, error) {
	cur, err := o.Resume(ctx, invID)
	if err != nil {
		return "", err
	}
	if cur.IsTerminal() {
		return cur, nil
	}
	poll := o.AcquirePoll
	if poll <= 0 {
		poll = 500 * time.Millisecond
	}
	for {
		err := o.acquire(ctx, invID)
		if err == nil {
			break
		}
		if !errors.Is(err, ErrLeaseHeld) {
			return cur, err
		}
		select {
		case <-ctx.Done():
			return cur, fmt.Errorf("%w (gave up waiting: %v)", err, ctx.Err())
		case <-time.After(poll):
		}
	}
	lost := false
	defer func() {
		if !lost {
			_ = o.Store.ReleaseLease(context.Background(), invID, o.Holder)
		}
	}()
	for i := 0; i < maxSteps; i++ {
		cur, err = o.Resume(ctx, invID)
		if err != nil {
			return cur, err
		}
		if cur.IsTerminal() {
			return cur, nil
		}
		s, err := o.runStep(ctx, invID, cur)
		if err != nil {
			lost = errors.Is(err, ErrLeaseLost)
			return s, err
		}
		if s.IsTerminal() {
			return s, nil
		}
	}
	return "", fmt.Errorf("exceeded %d steps without reaching terminal state", maxSteps)
}
