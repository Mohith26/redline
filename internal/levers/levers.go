// Package levers implements the 12 experiment levers from SPEC Section 7.3.
//
// Each lever implements:
//
//	Apply(ctx, env)   turn the lever on
//	Revert(ctx)       turn it off (idempotent)
//
// Levers that are "environment" (L3 cpu, L4 memory, L11 client_retry, L12
// lb_policy) are typically applied once at experiment setup and reverted at
// teardown. "Trigger" levers (L2 capacity_loss, L5 dep_latency, L6 dep_errors,
// L7 partition, L8 cache_flush, L9 restart_wave) are applied for a duration T
// during the trigger window.
//
// L1 (load) and L10 (mix_shift) and L11 (client_retry) are implemented by the
// traffic generator (rl-load). They appear here only as typed config so planner
// code has a single place to validate them.
package levers

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/Mohith26/redline/internal/sandbox"
)

// Env wraps the runtime objects a lever needs. Most levers need the Sandbox
// (so they can shell out to docker) and the list of containers in the fleet.
type Env struct {
	Sandbox *sandbox.Sandbox
	// Fleet maps a logical name (e.g. "gateway", "mailbox", "cache") to a
	// slice of containers that back it. Replicas for the entry service live
	// under its logical name.
	Fleet map[string][]*sandbox.Container
	// Toxiproxy is the admin URL for the toxiproxy container (http://ip:8474)
	// used by network levers (L5-L7). Empty disables network levers.
	Toxiproxy string
	// LBControlURL is the base URL for rl-lb's control plane (http://ip:9090).
	// Required for L12 lb_policy.
	LBControlURL string
	// FlushCommands maps a dep name to a command run via docker exec. Used by
	// L8 cache_flush. Falls back to ["redis-cli","FLUSHALL"] if a dep is
	// missing.
	FlushCommands map[string][]string
}

// Lever is one experiment knob with reversible side effects.
type Lever interface {
	// ID is one of L1..L12 (upper case).
	ID() string
	// Name is a short human label.
	Name() string
	// Apply installs the lever's effect.
	Apply(ctx context.Context, env *Env) error
	// Revert undoes the lever; must be safe to call when Apply was never
	// called or already reverted.
	Revert(ctx context.Context, env *Env) error
}

// errAlreadyApplied is returned if Apply is called twice without a Revert.
var errAlreadyApplied = errors.New("lever already applied")

// baseState is embedded by every lever to guard Apply/Revert idempotency.
type baseState struct {
	mu      sync.Mutex
	applied bool
}

func (b *baseState) markApplied() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.applied {
		return errAlreadyApplied
	}
	b.applied = true
	return nil
}

func (b *baseState) clearApplied() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	was := b.applied
	b.applied = false
	return was
}

// requireService returns the container slice for service, or an error. If idx
// is -1 the entire slice is returned (nil is a valid return).
func requireService(env *Env, service string) ([]*sandbox.Container, error) {
	if env == nil || env.Fleet == nil {
		return nil, fmt.Errorf("env has no fleet")
	}
	cs, ok := env.Fleet[service]
	if !ok || len(cs) == 0 {
		return nil, fmt.Errorf("service %q not in fleet", service)
	}
	return cs, nil
}

// pickReplicas returns the first n containers for service. If n is larger than
// available it returns all of them.
func pickReplicas(env *Env, service string, n int) ([]*sandbox.Container, error) {
	cs, err := requireService(env, service)
	if err != nil {
		return nil, err
	}
	if n > len(cs) {
		n = len(cs)
	}
	return cs[:n], nil
}

