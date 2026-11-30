package fixer

import (
	"strings"
	"testing"
)

func ok() Evidence {
	return Evidence{Repeats: 3, BeforeGoodput: 1, AfterGoodput: 1, BeforeP99MS: 100, AfterP99MS: 100,
		EdgeMeasured: true, EdgeBefore: 1.4, EdgeAfterLower: 1.8, EdgeStep: 0.2}
}

func TestAccept(t *testing.T) {
	if a, r := Decide(ok(), DefaultLimits()); !a {
		t.Fatalf("rejected: %s", r)
	}
}

func TestImprovementsNeverReject(t *testing.T) {
	e := ok()
	e.AfterGoodput, e.AfterP99MS = 1.0, 40 // p99 improved a lot
	e.BeforeGoodput = 0.97                 // goodput improved
	if a, r := Decide(e, DefaultLimits()); !a {
		t.Fatalf("improvement rejected: %s", r)
	}
}

func TestRejections(t *testing.T) {
	cases := map[string]func(*Evidence){
		"still in":     func(e *Evidence) { e.BadRepeats = 1 },
		"goodput":      func(e *Evidence) { e.AfterGoodput = 0.9 },
		"p99":          func(e *Evidence) { e.AfterP99MS = 120 },
		"did not move": func(e *Evidence) { e.EdgeAfterLower = 1.5 },
		"of 3":         func(e *Evidence) { e.Repeats = 2 },
		"re-traced":    func(e *Evidence) { e.EdgeMeasured = false },
	}
	for want, mut := range cases {
		e := ok()
		mut(&e)
		a, r := Decide(e, DefaultLimits())
		if a || !strings.Contains(r, want) {
			t.Fatalf("%s: accepted=%v reason=%q", want, a, r)
		}
	}
}
