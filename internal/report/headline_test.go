package report

import (
	"strings"
	"testing"
)

func TestHeadlineMetastable(t *testing.T) {
	h := Headline(RedlineTuple{
		Target:        "mailgate",
		Load:          1.4,
		CapacityLossN: 2,
		CapacityMode:  "hang",
		DurationS:     20,
		CPUCores:      8,
	}, "METASTABLE")
	if !strings.Contains(h, "mailgate") || !strings.Contains(h, "2 replicas hang for 20 s") {
		t.Fatalf("got: %s", h)
	}
	if !strings.Contains(h, "1.4x normal") {
		t.Fatalf("missing load phrase: %s", h)
	}
	if !strings.Contains(h, "8 cores") {
		t.Fatalf("missing cores phrase: %s", h)
	}
	if !strings.HasSuffix(h, ".") {
		t.Fatalf("not a sentence: %s", h)
	}
}

func TestHeadlineCrashLoop(t *testing.T) {
	h := Headline(RedlineTuple{Target: "liarhealth", Load: 1.0, CapacityLossN: 0}, "CRASH_LOOP")
	if !strings.Contains(h, "liarhealth restarts repeatedly") {
		t.Fatalf("got: %s", h)
	}
}

func TestHeadlineNumbersOnly(t *testing.T) {
	// No number should be invented: an empty RedlineTuple should still produce
	// a grammatical sentence without hallucinated numbers.
	h := Headline(RedlineTuple{Target: "x"}, "COLLAPSE_RECOVERED")
	if strings.ContainsAny(h, "1234567890") {
		t.Fatalf("headline hallucinated numbers: %s", h)
	}
}

func TestHeadlineSurgeAndOf(t *testing.T) {
	h := Headline(RedlineTuple{Target: "svc", Load: 1.6, LoadSurge: true, DurationS: 30, ClientRetryMax: -1}, "COLLAPSE_RECOVERED")
	if !strings.Contains(h, "load surges to 1.6x normal for 30 s") {
		t.Fatalf("got: %s", h)
	}
	h = Headline(RedlineTuple{Target: "svc", RestartWave: 1, Replicas: 6, LBPolicy: "least_conn"}, "COLLAPSE_RECOVERED")
	if !strings.Contains(h, "1 of 6 replicas restart together") || !strings.Contains(h, "least conn") {
		t.Fatalf("got: %s", h)
	}
}

func TestHeadlineOmitsImpossibleFleetSize(t *testing.T) {
	h := Headline(RedlineTuple{Target: "svc", CapacityLossN: 2, Replicas: 1, DurationS: 60, Load: 1.5}, "METASTABLE_STUCK")
	if strings.Contains(h, "2 of 1") {
		t.Fatalf("headline claims an impossible fleet: %q", h)
	}
}
