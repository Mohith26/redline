package schemas

import (
	"encoding/json"
	"strings"
	"testing"
)

// Fixture: a valid investigation.
const validInvestigation = `{
  "id": "inv_01HZZ",
  "target": {"kind": "repo", "ref": "bench/targets/mailgate", "commit": "abc123"},
  "profile": "fast",
  "seed": 42,
  "budget": {"runs": 30, "llm_tokens": 400000, "llm_usd": 0},
  "state": "TESTING",
  "created_at": "2026-11-30T07:00:00Z"
}`

// The spec calls the state TESTING in the example but the enum is strict; we
// test both: valid states and that a bad state is rejected.
const validInvestigationState = `{
  "id": "inv_01HZZ",
  "target": {"kind": "repo", "ref": "bench/targets/mailgate"},
  "profile": "fast",
  "seed": 42,
  "budget": {"runs": 30, "llm_tokens": 400000, "llm_usd": 0},
  "state": "TEST",
  "created_at": "2026-11-30T07:00:00Z"
}`

const validServiceMap = `{
  "services": [{
    "name": "gateway",
    "replicas": 6,
    "port": 8080,
    "lang": "go",
    "knobs": [{"kind":"lock","name":"sessionsMu","scope":"global","evidence":"gateway/session.go:88"}]
  }],
  "edges": [{"from":"gateway","to":"mailbox","proto":"http"}],
  "routes": [{"service":"gateway","method":"GET","path":"/inbox/{user}","evidence":"gateway/main.go:40"}]
}`

const validHypothesis = `{
  "id": "hyp_lock_1",
  "author": "suspect.lock_core",
  "class": "lock_contention_core_scaling",
  "mechanism": "Every request takes a package-level mutex; more cores means more contention and less throughput.",
  "evidence": [{"file":"gateway/session.go","line":88,"quote":"sessionsMu.Lock()"}],
  "env": {"cpu_cores": [2,8], "client_retry": {"max":3, "backoff":"none", "timeout_ms": 1000}},
  "trigger": {"capacity_loss": {"n":2,"mode":"hang"}, "load": 1.5, "duration_s": 20},
  "predicted_verdict": "METASTABLE",
  "signals": ["throughput_falls_with_cores","cpu_saturated"],
  "falsifier": "If 8-core throughput at baseline load is not lower than 2-core throughput, the core-scaling part is false.",
  "prior": 0.6
}`

const invalidHypothesisMissingEvidence = `{
  "id": "hyp_lock_1",
  "author": "suspect.lock_core",
  "class": "lock_contention_core_scaling",
  "mechanism": "Takes a package-level mutex on every request.",
  "evidence": [],
  "env": {},
  "trigger": {"duration_s": 20},
  "predicted_verdict": "METASTABLE",
  "signals": ["cpu_saturated"],
  "falsifier": "none",
  "prior": 0.6
}`

func TestValidateInvestigation(t *testing.T) {
	v, err := Get()
	if err != nil { t.Fatal(err) }
	if err := v.ValidateJSON(KindInvestigation, []byte(validInvestigationState)); err != nil {
		t.Fatalf("expected valid: %v", err)
	}
	// Spec example used "TESTING" which is not in our enum; must reject.
	if err := v.ValidateJSON(KindInvestigation, []byte(validInvestigation)); err == nil {
		t.Fatalf("expected rejection of unknown state")
	}
}

func TestValidateServiceMap(t *testing.T) {
	v, err := Get()
	if err != nil { t.Fatal(err) }
	if err := v.ValidateJSON(KindServiceMap, []byte(validServiceMap)); err != nil {
		t.Fatalf("expected valid: %v", err)
	}
}

func TestValidateHypothesis(t *testing.T) {
	v, err := Get()
	if err != nil { t.Fatal(err) }
	if err := v.ValidateJSON(KindHypothesis, []byte(validHypothesis)); err != nil {
		t.Fatalf("expected valid: %v", err)
	}
	if err := v.ValidateJSON(KindHypothesis, []byte(invalidHypothesisMissingEvidence)); err == nil {
		t.Fatal("expected rejection of empty evidence")
	}
}

func TestKinds(t *testing.T) {
	v, err := Get()
	if err != nil { t.Fatal(err) }
	_ = v
	kinds := Kinds()
	want := []Kind{KindExperiment, KindFinding, KindFix, KindHypothesis, KindInvestigation, KindReplay, KindRun, KindServiceMap, KindVerdict}
	if len(kinds) != len(want) {
		t.Fatalf("got %d kinds, want %d: %v", len(kinds), len(want), kinds)
	}
	for i, k := range kinds {
		if k != want[i] { t.Fatalf("kind[%d] = %s, want %s", i, k, want[i]) }
	}
}

func TestBadJSONRejected(t *testing.T) {
	v, err := Get()
	if err != nil { t.Fatal(err) }
	if err := v.ValidateJSON(KindHypothesis, []byte("not json")); err == nil {
		t.Fatal("expected invalid JSON to be rejected")
	}
	if err := v.ValidateJSON("unknown", []byte("{}")); err == nil {
		t.Fatal("expected unknown kind to be rejected")
	}
}

func TestSchemasAreJSON(t *testing.T) {
	entries, err := files.ReadDir(".")
	if err != nil { t.Fatal(err) }
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".schema.json") { continue }
		b, err := files.ReadFile(e.Name())
		if err != nil { t.Fatal(err) }
		var v any
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatalf("%s is not valid JSON: %v", e.Name(), err)
		}
	}
}
