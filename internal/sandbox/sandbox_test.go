package sandbox

import (
	"testing"
)

func TestNamePrefix(t *testing.T) {
	s := New("abc123")
	if s.NetworkName != "rl-abc123" {
		t.Fatalf("network name = %q, want rl-abc123", s.NetworkName)
	}
	if s.InvestigationID != "abc123" {
		t.Fatalf("investigation id mismatch")
	}
}

func TestReaperRefusesEmptyID(t *testing.T) {
	if _, err := Reap(testContext(t), ""); err == nil {
		t.Fatalf("expected error for empty investigation id")
	}
}
