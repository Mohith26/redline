package harness

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseTarget(t *testing.T) {
	y := `name: mailgate
entry: gateway
port: 8080
replicas: 6
dependencies:
  - mailbox
  - postgres
traffic:
  baseline_rps: 400
`
	tgt, err := parseTarget([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	if tgt.Name != "mailgate" {
		t.Fatalf("name=%s", tgt.Name)
	}
	if tgt.Port != 8080 {
		t.Fatalf("port=%d", tgt.Port)
	}
	if tgt.Replicas != 6 {
		t.Fatalf("replicas=%d", tgt.Replicas)
	}
	if len(tgt.Dependencies) != 2 {
		t.Fatalf("deps=%v", tgt.Dependencies)
	}
	if tgt.Traffic.BaselineRPS != 400 {
		t.Fatalf("rps=%d", tgt.Traffic.BaselineRPS)
	}
}

func TestParseTruth(t *testing.T) {
	y := `bug_class: lock_contention_core_scaling
location: gateway/session.go
location_from: 80
location_to: 120
expected_verdict: METASTABLE
signals:
  - cpu_saturated
  - throughput_falls_with_cores
`
	tr, err := parseTruth([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	if tr.BugClass != "lock_contention_core_scaling" {
		t.Fatalf("class=%s", tr.BugClass)
	}
	if tr.ExpectedVerdict != "METASTABLE" {
		t.Fatalf("verdict=%s", tr.ExpectedVerdict)
	}
	if len(tr.Signals) != 2 {
		t.Fatalf("signals=%v", tr.Signals)
	}
}

func TestLoadTargetsAndMissingIsOK(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "a"), 0o755)
	os.WriteFile(filepath.Join(dir, "a", "target.yaml"), []byte("name: a\nport: 80"), 0o644)
	// b has no target.yaml - must be skipped silently.
	os.MkdirAll(filepath.Join(dir, "b"), 0o755)
	tgts, err := LoadTargets(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(tgts) != 1 {
		t.Fatalf("got %d", len(tgts))
	}
}
