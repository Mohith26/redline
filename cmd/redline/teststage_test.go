package main

import (
	"testing"

	"github.com/Mohith26/redline/internal/types"
)

type typesHypothesis = types.Hypothesis
type typesTrigger = types.Trigger

// Section 8.3 decision table.
func TestDecideStatus(t *testing.T) {
	esc0 := &levelResult{Bad: 0, Runs: 3, Conclusive: 3}
	cases := []struct {
		name        string
		own         levelResult
		esc         *levelResult
		cs, cr      int
		sig, budget bool
		want, at    string
	}{
		{"0/3 own, 0/3 at escalation -> REFUTED", levelResult{Bad: 0, Runs: 3, Conclusive: 3}, esc0, 0, 0, false, false, StatusRefuted, ""},
		{"0/2 own, 0/3 at escalation -> UNRESOLVED (8.3 needs 0 of 3)", levelResult{Bad: 0, Runs: 2, Conclusive: 2}, esc0, 0, 0, false, false, StatusUnresolved, ""},
		{"0/3 own with one INCONCLUSIVE -> UNRESOLVED", levelResult{Bad: 0, Runs: 3, Conclusive: 2, Inconclusive: 1}, esc0, 0, 0, false, false, StatusUnresolved, ""},
		{"1/3 own, 0 at escalation -> UNRESOLVED", levelResult{Bad: 1, Runs: 3}, esc0, 0, 0, false, false, StatusUnresolved, ""},
		{"1/3 own, 1/3 at escalation -> UNRESOLVED", levelResult{Bad: 1, Runs: 3}, &levelResult{Bad: 1, Runs: 3}, 0, 0, false, false, StatusUnresolved, ""},
		{"2/2 own, controls 2/2 stable, signal -> CONFIRMED", levelResult{Bad: 2, Runs: 2}, nil, 2, 2, true, false, StatusConfirmed, "own"},
		{"2/3 own, controls 2/3 stable, no signal -> UNEXPLAINED", levelResult{Bad: 2, Runs: 3}, nil, 2, 3, false, false, StatusConfirmedUnexplained, "own"},
		{"2/3 own, controls 1/3 stable -> UNRESOLVED", levelResult{Bad: 2, Runs: 3}, nil, 1, 3, true, false, StatusUnresolved, ""},
		{"0/2 own, 2/2 escalation, controls ok -> CONFIRMED at escalation", levelResult{Bad: 0, Runs: 2}, &levelResult{Bad: 2, Runs: 2}, 2, 2, true, false, StatusConfirmed, "escalation"},
		{"budget ended mid-own -> UNRESOLVED", levelResult{Bad: 0, Runs: 1}, nil, 0, 0, false, true, StatusUnresolved, ""},
	}
	for _, c := range cases {
		got, at, _ := decideStatus(c.own, c.esc, c.cs, c.cr, c.sig, c.budget)
		if got != c.want || at != c.at {
			t.Errorf("%s: got %s/%q want %s/%q", c.name, got, at, c.want, c.at)
		}
	}
}

func TestEscalateIsLouder(t *testing.T) {
	rc := &runCtx{}
	h := rc.normalize(hypForTest())
	e := rc.escalate(h)
	if e.Trigger.Load <= h.Trigger.Load || e.Trigger.DurationS <= h.Trigger.DurationS {
		t.Fatalf("escalation not louder: %+v -> %+v", h.Trigger, e.Trigger)
	}
}

func hypForTest() typesHypothesis {
	return typesHypothesis{ID: "h", PredictedVerdict: "METASTABLE", Trigger: typesTrigger{Load: 1.4, DurationS: 20}}
}
