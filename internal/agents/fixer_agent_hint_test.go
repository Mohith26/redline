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
