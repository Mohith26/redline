// Package orch is the durable orchestrator for a Redline investigation.
//
// State machine (spec Section 10):
//
//   INTAKE -> BUILD -> FLEET_UP -> BASELINE -> MAP -> SUSPECT -> PLAN
//          -> TEST -> TRACE -> FIX -> VERIFY -> REPORT -> DONE
//
// FAILED is a terminal error state. Each state has a deterministic step ID of
// the form "<investigation_id>/<state>/<n>". Steps are idempotent: before doing
// work, check the event log; side effects in Docker/files are tagged with the
// step ID so a re-run can adopt or clean them.
package orch

import "fmt"

// State is a phase of the investigation.
type State string

const (
	StateIntake   State = "INTAKE"
	StateBuild    State = "BUILD"
	StateFleetUp  State = "FLEET_UP"
	StateBaseline State = "BASELINE"
	StateMap      State = "MAP"
	StateSuspect  State = "SUSPECT"
	StatePlan     State = "PLAN"
	StateTest     State = "TEST"
	StateTrace    State = "TRACE"
	StateFix      State = "FIX"
	StateVerify   State = "VERIFY"
	StateReport   State = "REPORT"
	StateDone     State = "DONE"
	StateFailed   State = "FAILED"
)

// Linear is the canonical forward order of states.
var Linear = []State{
	StateIntake, StateBuild, StateFleetUp, StateBaseline,
	StateMap, StateSuspect, StatePlan, StateTest, StateTrace,
	StateFix, StateVerify, StateReport, StateDone,
}

// IsTerminal reports whether s is a terminal state.
func (s State) IsTerminal() bool { return s == StateDone || s == StateFailed }

// Valid reports whether s is a known state.
func (s State) Valid() bool {
	switch s {
	case StateIntake, StateBuild, StateFleetUp, StateBaseline,
		StateMap, StateSuspect, StatePlan, StateTest, StateTrace,
		StateFix, StateVerify, StateReport, StateDone, StateFailed:
		return true
	}
	return false
}

// Next returns the normal successor state; for terminal/failed it returns the same state.
func (s State) Next() State {
	if s == StateFailed || s == StateDone {
		return s
	}
	for i, st := range Linear {
		if st == s && i+1 < len(Linear) {
			return Linear[i+1]
		}
	}
	return StateFailed
}

// StepID builds a deterministic step id.
func StepID(invID string, s State, n int) string {
	return fmt.Sprintf("%s/%s/%d", invID, string(s), n)
}
