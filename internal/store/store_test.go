package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "r.db"))
	if err != nil { t.Fatalf("open: %v", err) }
	t.Cleanup(func() { s.Close() })
	return s
}

func TestInvestigationLifecycle(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	inv := Investigation{
		ID: "inv_a",
		TargetJSON: `{"kind":"path","ref":"bench/targets/mailgate"}`,
		Profile: "fast",
		Seed: 42,
		BudgetJSON: `{"runs":30,"llm_tokens":0,"llm_usd":0}`,
		State: "INTAKE",
		CreatedAt: time.Now(),
	}
	if err := s.CreateInvestigation(ctx, inv); err != nil { t.Fatal(err) }
	// Idempotent create.
	if err := s.CreateInvestigation(ctx, inv); err != nil { t.Fatal(err) }
	got, err := s.GetInvestigation(ctx, "inv_a")
	if err != nil { t.Fatal(err) }
	if got.State != "INTAKE" { t.Fatalf("state = %s", got.State) }
	if err := s.UpdateState(ctx, "inv_a", "BUILD"); err != nil { t.Fatal(err) }
	got, _ = s.GetInvestigation(ctx, "inv_a")
	if got.State != "BUILD" { t.Fatalf("state after update = %s", got.State) }

	if _, err := s.GetInvestigation(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestEventIdempotency(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	must(t, s.CreateInvestigation(ctx, Investigation{ID: "inv_b", TargetJSON:"{}", Profile:"fast", Seed:1, BudgetJSON:"{}", State:"INTAKE", CreatedAt: time.Now()}))

	ev := Event{InvestigationID: "inv_b", StepID: "s1", State: "INTAKE", Kind: "start", At: time.Now()}
	if err := s.LogEvent(ctx, ev); err != nil { t.Fatal(err) }
	if err := s.LogEvent(ctx, ev); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("expected ErrDuplicate on re-log, got %v", err)
	}
	ev.Kind = "complete"
	if err := s.LogEvent(ctx, ev); err != nil { t.Fatal(err) }

	done, err := s.HasCompletedStep(ctx, "inv_b", "s1")
	if err != nil { t.Fatal(err) }
	if !done { t.Fatalf("expected step to be completed") }

	evs, err := s.ListEvents(ctx, "inv_b")
	if err != nil { t.Fatal(err) }
	if len(evs) != 2 { t.Fatalf("got %d events, want 2", len(evs)) }
}

func TestLease(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	must(t, s.CreateInvestigation(ctx, Investigation{ID: "inv_c", TargetJSON:"{}", Profile:"fast", Seed:1, BudgetJSON:"{}", State:"INTAKE", CreatedAt: time.Now()}))

	exp, err := s.AcquireLease(ctx, "inv_c", "orch-A", 100*time.Millisecond)
	if err != nil { t.Fatal(err) }
	if time.Until(exp) <= 0 { t.Fatal("lease expiry in past") }

	// Another holder cannot take it while fresh.
	if _, err := s.AcquireLease(ctx, "inv_c", "orch-B", 100*time.Millisecond); err == nil {
		t.Fatal("expected conflict")
	}
	// Same holder renews.
	if _, err := s.AcquireLease(ctx, "inv_c", "orch-A", 100*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	// After expiry, another holder succeeds.
	time.Sleep(120 * time.Millisecond)
	if _, err := s.AcquireLease(ctx, "inv_c", "orch-B", 100*time.Millisecond); err != nil {
		t.Fatalf("expected takeover, got %v", err)
	}
	if err := s.ReleaseLease(ctx, "inv_c", "orch-B"); err != nil { t.Fatal(err) }
}

func TestArtifacts(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	must(t, s.CreateInvestigation(ctx, Investigation{ID: "inv_d", TargetJSON:"{}", Profile:"fast", Seed:1, BudgetJSON:"{}", State:"INTAKE", CreatedAt: time.Now()}))
	if err := s.PutArtifact(ctx, "inv_d", "servicemap", "json", []byte(`{"x":1}`)); err != nil { t.Fatal(err) }
	b, kind, err := s.GetArtifact(ctx, "inv_d", "servicemap")
	if err != nil { t.Fatal(err) }
	if string(b) != `{"x":1}` || kind != "json" { t.Fatalf("got %s / %s", b, kind) }
	// Replace
	if err := s.PutArtifact(ctx, "inv_d", "servicemap", "json", []byte(`{"x":2}`)); err != nil { t.Fatal(err) }
	b, _, _ = s.GetArtifact(ctx, "inv_d", "servicemap")
	if string(b) != `{"x":2}` { t.Fatalf("got %s", b) }
}

func must(t *testing.T, err error) { t.Helper(); if err != nil { t.Fatal(err) } }
