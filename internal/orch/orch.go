package orch

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Mohith26/redline/internal/store"
)

// LeaseTTL is the default lease duration; renewed every LeaseTTL/3.
const LeaseTTL = 15 * time.Second

// StepFn executes the side effects of one state transition.
// It is given the investigation id and must be idempotent: the caller logs an
// event once the function returns nil.
type StepFn func(ctx context.Context, invID string) error

// Orchestrator drives one investigation's state machine.
type Orchestrator struct {
	Store  *store.Store
	Holder string           // this process id, e.g. "orch-<pid>"
	Steps  map[State]StepFn // handlers for each non-terminal state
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

// RunOnce advances the state machine by one step: acquires a lease, executes
// the handler for the current state (if any and not already completed), logs
// a completion event, then transitions to the next state. Returns the new
// state.
func (o *Orchestrator) RunOnce(ctx context.Context, invID string) (State, error) {
	cur, err := o.Resume(ctx, invID)
	if err != nil {
		return "", err
	}
	if cur.IsTerminal() {
		return cur, nil
	}
	if _, err := o.Store.AcquireLease(ctx, invID, o.Holder, LeaseTTL); err != nil {
		return cur, err
	}
	defer o.Store.ReleaseLease(ctx, invID, o.Holder)

	step := StepID(invID, cur, 0)
	done, err := o.Store.HasCompletedStep(ctx, invID, step)
	if err != nil {
		return cur, err
	}
	if !done {
		_ = o.Store.LogEvent(ctx, store.Event{InvestigationID: invID, StepID: step, State: string(cur), Kind: "start"})
		if fn, ok := o.Steps[cur]; ok && fn != nil {
			if err := fn(ctx, invID); err != nil {
				_ = o.Store.LogEvent(ctx, store.Event{InvestigationID: invID, StepID: step, State: string(cur), Kind: "fail", Details: map[string]any{"error": err.Error()}})
				_ = o.Store.UpdateState(ctx, invID, string(StateFailed))
				return StateFailed, err
			}
		}
		if err := o.Store.LogEvent(ctx, store.Event{InvestigationID: invID, StepID: step, State: string(cur), Kind: "complete"}); err != nil && !errors.Is(err, store.ErrDuplicate) {
			return cur, err
		}
	}
	next := cur.Next()
	if err := o.Store.UpdateState(ctx, invID, string(next)); err != nil {
		return cur, err
	}
	return next, nil
}

// RunToDone advances until the investigation reaches DONE or FAILED.
// Bounded by max steps to protect against bugs.
func (o *Orchestrator) RunToDone(ctx context.Context, invID string, maxSteps int) (State, error) {
	for i := 0; i < maxSteps; i++ {
		s, err := o.RunOnce(ctx, invID)
		if err != nil {
			return s, err
		}
		if s.IsTerminal() {
			return s, nil
		}
	}
	return "", fmt.Errorf("exceeded %d steps without reaching terminal state", maxSteps)
}
