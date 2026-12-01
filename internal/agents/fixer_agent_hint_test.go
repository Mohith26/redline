package agents

import (
	"strings"
	"testing"
)

func TestApplyEditsIgnoresIndentation(t *testing.T) {
	src := "func f() {\n\tx := 1\n\treturn x\n}\n"
	out, err := ApplyEdits(map[string]string{"m.go": src}, []FixEdit{{File: "m.go", Find: "    x := 1\n    return x", Replace: "\tx := 2\n\treturn x"}})
	if err != nil {
		t.Fatal(err)
	}
	if out["m.go"] != "func f() {\n\tx := 2\n\treturn x\n}\n" {
		t.Fatalf("got %q", out["m.go"])
	}
}

func TestApplyEditsElidedFindGetsExactRegion(t *testing.T) {
	src := "package main\n\nfunc registerNonce(user string, nonce uint64) error {\n\tmu.Lock()\n\tdefer mu.Unlock()\n\treturn post(user)\n}\n"
	_, err := ApplyEdits(map[string]string{"m.go": src}, []FixEdit{{File: "m.go", Find: "func registerNonce(user string, nonce uint64) error { ... httpClient.Post(...); ... }", Replace: "x"}})
	if err == nil {
		t.Fatal("elided find must not apply")
	}
	msg := err.Error()
	if !strings.Contains(msg, "do not abbreviate") || !strings.Contains(msg, "from line 3") || !strings.Contains(msg, "\tdefer mu.Unlock()") {
		t.Fatalf("hint missing: %q", msg)
	}
}

func TestApplyEditsUndoesOverEscaping(t *testing.T) {
	src := "func g() error {\n\tresp, err := post(fmt.Sprintf(\"%s/x\", u))\n\treturn err\n}\n"
	find := `\tresp, err := post(fmt.Sprintf\(\"%s/x\", u\)\)\n\treturn err`
	out, err := ApplyEdits(map[string]string{"m.go": src}, []FixEdit{{File: "m.go", Find: find, Replace: `\tresp, err := post(u)\n\treturn err`}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out["m.go"], "\tresp, err := post(u)\n\treturn err\n}") {
		t.Fatalf("got %q", out["m.go"])
	}
}

func TestApplyEditsFuzzyNeedsNearIdenticalUniqueBlock(t *testing.T) {
	src := "func a() {\n\tmu.Lock()\n\tdefer mu.Unlock()\n\tdoNetworkCall(user, nonce)\n\tcounter++\n}\n\nfunc b() {\n\treturn\n}\n"
	// One character off (nonc vs nonce): near-identical, applies.
	out, err := ApplyEdits(map[string]string{"m.go": src}, []FixEdit{{File: "m.go", Find: "mu.Lock()\ndefer mu.Unlock()\ndoNetworkCall(user, nonc)\ncounter++", Replace: "\tcounter++"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out["m.go"], "mu.Lock") || !strings.Contains(out["m.go"], "func b()") {
		t.Fatalf("got %q", out["m.go"])
	}
	// Mostly different text: refused.
	if _, err := ApplyEdits(map[string]string{"m.go": src}, []FixEdit{{File: "m.go", Find: "lock everything\nthen call the network\nthen bump the counter", Replace: "x"}}); err == nil {
		t.Fatal("dissimilar find applied")
	}
}

func TestApplyRangeEdits(t *testing.T) {
	src := "a\nb\nc\nd\ne\n"
	out, err := ApplyEdits(map[string]string{"f": src}, []FixEdit{
		{File: "f", StartLine: 4, EndLine: 4, Replace: "  4| D1\n  5| D2"}, // copied number prefixes are stripped
		{File: "f", StartLine: 1, EndLine: 2, Replace: `A\nB\nB2`},         // literal backslash-n is undone
	})
	if err != nil {
		t.Fatal(err)
	}
	if out["f"] != "A\nB\nB2\nc\nD1\nD2\ne\n" {
		t.Fatalf("got %q", out["f"])
	}
	if _, err := ApplyEdits(map[string]string{"f": src}, []FixEdit{{File: "f", StartLine: 4, EndLine: 9, Replace: "x"}}); err == nil || !strings.Contains(err.Error(), "not within 1-5") {
		t.Fatalf("range error: %v", err)
	}
	if _, err := ApplyEdits(map[string]string{"f": src}, []FixEdit{{File: "f", StartLine: 1, EndLine: 3, Replace: "x"}, {File: "f", StartLine: 3, EndLine: 4, Replace: "y"}}); err == nil || !strings.Contains(err.Error(), "overlap") {
		t.Fatalf("overlap error: %v", err)
	}
	if got := numberLines("x\ny\n"); got != "   1| x\n   2| y\n" {
		t.Fatalf("numberLines %q", got)
	}
}

func TestApplyRangeEditDropsDuplicatedBoundaryLines(t *testing.T) {
	src := "// doc\nfunc f() {\n\tx()\n}\nfunc g() {}\n"
	out, err := ApplyEdits(map[string]string{"f": src}, []FixEdit{{File: "f", StartLine: 3, EndLine: 3, Replace: "func f() {\n\ty()\n}"}})
	if err != nil {
		t.Fatal(err)
	}
	if out["f"] != "// doc\nfunc f() {\n\ty()\n}\nfunc g() {}\n" {
		t.Fatalf("got %q", out["f"])
	}
}
