package agents

import (
	"context"
	"testing"

	"github.com/Mohith26/redline/internal/llm"
)

func TestBudget(t *testing.T) {
	b := NewBudget(1000, 1.0)
	if err := b.Reserve(500, 0.3); err != nil {
		t.Fatal(err)
	}
	b.Commit(500, 0.3)
	if err := b.Reserve(600, 0); err == nil {
		t.Fatal("expected exceeded")
	}
	if err := b.Reserve(400, 0.8); err == nil {
		t.Fatal("expected exceeded by USD")
	}
}

func TestCitationValidator(t *testing.T) {
	raw := []byte(`{"evidence":[{"file":"gateway/session.go","line":88,"quote":"sessionsMu.Lock"}]}`)
	err := validateCitations(context.Background(), raw, func(ctx context.Context, file string, line int) (string, error) {
		// Simulate: real line 88 has "sessionsMu.Lock()"
		if file == "gateway/session.go" && line == 88 {
			return "	sessionsMu.Lock()", nil
		}
		return "", nil
	})
	if err != nil {
		t.Fatalf("expected ok: %v", err)
	}

	// Quote not near line.
	err = validateCitations(context.Background(), raw, func(ctx context.Context, file string, line int) (string, error) {
		return "unrelated", nil
	})
	if err == nil {
		t.Fatal("expected failure for missing quote")
	}
}

func TestDefaultPrompts(t *testing.T) {
	p := DefaultPrompts()
	if _, ok := p.Get(RoleCartographer); !ok {
		t.Fatal("missing cartographer")
	}
	for _, r := range SuspectRoles {
		if _, ok := p.Get(r); !ok {
			t.Fatalf("missing %s", r)
		}
	}
}

func TestCallRejectsSecret(t *testing.T) {
	// Use a mock provider that would answer; but prompt has a secret, so we reject before send.
	mock := &mockP{text: `{}`}
	r := &Runner{Provider: mock, Prompts: DefaultPrompts()}
	_, err := r.Call(context.Background(), RoleCartographer, "test", map[string]any{
		"DeterministicFacts": "ghp_abcdefghijklmnopqrstuvwxyz01234567",
		"RepoTree":           "",
		"FileExcerpts":       "",
	})
	if err == nil {
		t.Fatal("expected refusal")
	}
	if mock.calls != 0 {
		t.Fatal("provider should not have been called")
	}
}

type mockP struct {
	text  string
	calls int
}

func (m *mockP) Name() string { return "mock" }
func (m *mockP) Generate(ctx context.Context, req llm.Request) (llm.Response, error) {
	m.calls++
	return llm.Response{Text: m.text, Model: req.Model, Tokens: llm.Tokens{Total: 10}}, nil
}
