package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNormalise(t *testing.T) {
	cases := map[string]float64{
		"42":     42,
		"3.14":   3.14,
		"500ms":  500,
		"1.4x":   1.4,
		"50%":    0.5,
		"8080":   8080,
	}
	for in, want := range cases {
		got, ok := normalise(in)
		if !ok { t.Fatalf("%q: ok=false", in) }
		if got != want { t.Fatalf("%q: got %v want %v", in, got, want) }
	}
}

func TestScanInlineInputs(t *testing.T) {
	dir := t.TempDir()
	md := filepath.Join(dir, "x.md")
	if err := os.WriteFile(md, []byte(`<!-- inputs: port=8080 -->
Port is 8080 and timeout is 500ms.`), 0o644); err != nil {
		t.Fatal(err)
	}
	// results_dir with 500
	os.MkdirAll(filepath.Join(dir, "results"), 0o755)
	os.WriteFile(filepath.Join(dir, "results", "a.json"), []byte(`{"p99":500}`), 0o644)
	vals, err := loadResults(filepath.Join(dir, "results"))
	if err != nil { t.Fatal(err) }
	unmatched, err := scan(md, vals, 0.01)
	if err != nil { t.Fatal(err) }
	if len(unmatched) != 0 {
		t.Fatalf("expected none, got %v", unmatched)
	}
}

func TestScanCatchesUnknown(t *testing.T) {
	dir := t.TempDir()
	md := filepath.Join(dir, "x.md")
	os.WriteFile(md, []byte(`The value is 99 but nothing declares it.`), 0o644)
	unmatched, err := scan(md, nil, 0.01)
	if err != nil { t.Fatal(err) }
	if len(unmatched) != 1 {
		t.Fatalf("expected 1 unmatched, got %v", unmatched)
	}
}
