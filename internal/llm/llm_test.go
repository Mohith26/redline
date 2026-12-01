package llm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHashRequestStable(t *testing.T) {
	r := Request{Model: "x", User: "hi", Temperature: 0, Seed: 42, FormatJSON: true}
	k1 := hashRequest(r)
	k2 := hashRequest(r)
	if k1 != k2 {
		t.Fatal("hash not stable")
	}
	r.Seed = 43
	if hashRequest(r) == k1 {
		t.Fatal("hash should change with seed")
	}
}

func TestCassetteRecordReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.json")
	inner := &mockProvider{answer: "world"}
	rec, err := WrapCassette(inner, path, "record")
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Model: "test", User: "hello", Temperature: 0, Seed: 1}
	resp, err := rec.Generate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "world" {
		t.Fatalf("resp=%s", resp.Text)
	}
	if inner.calls != 1 {
		t.Fatalf("inner calls=%d", inner.calls)
	}

	// Re-use: same request should hit cache even in record mode.
	resp, err = rec.Generate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if inner.calls != 1 {
		t.Fatalf("inner calls=%d, want 1", inner.calls)
	}
	if rec.Size() != 1 {
		t.Fatalf("cassette size=%d", rec.Size())
	}

	// Reload and replay-only.
	rep, err := NewCassetteOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	resp, err = rep.Generate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "world" {
		t.Fatalf("resp=%s", resp.Text)
	}

	// Different request: miss.
	req2 := Request{Model: "test", User: "hi2", Seed: 1}
	if _, err := rep.Generate(context.Background(), req2); err == nil {
		t.Fatal("expected ErrNoCassette")
	}
}

func TestDisabledProviders(t *testing.T) {
	if _, err := New(Config{Provider: "anthropic"}); err == nil {
		t.Fatal("expected anthropic disabled")
	}
	if _, err := New(Config{Provider: "openai"}); err == nil {
		t.Fatal("expected openai disabled")
	}
}

func TestOllamaName(t *testing.T) {
	o := &OllamaProvider{Model: "qwen2.5:7b"}
	if o.Name() != "ollama" {
		t.Fatal()
	}
}

func TestRedact(t *testing.T) {
	cases := []string{
		"sk-1234567890abcdefghij1234567890",
		"sk-ant-abcdefghijklmnopqrstuvwxyz0123",
		"ghp_abcdefghijklmnopqrstuvwxyz01234567",
		"AKIAIOSFODNN7EXAMPLE",
		"password=hunter2",
	}
	for _, c := range cases {
		out := Redact(c)
		if !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("%s: not redacted -> %s", c, out)
		}
		if !HasSecret(c) {
			t.Fatalf("HasSecret(%s)=false", c)
		}
	}
}

type mockProvider struct {
	answer string
	calls  int
}

func (m *mockProvider) Name() string { return "mock" }
func (m *mockProvider) Generate(ctx context.Context, req Request) (Response, error) {
	m.calls++
	return Response{Text: m.answer, Model: req.Model, Tokens: Tokens{Total: 10}, Usd: 0, Elapsed: 1}, nil
}

func TestCassetteSaveRedactsSecrets(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/c.json"
	c, err := WrapCassette(&fakeSecretProvider{}, path, "record")
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Model: "m", User: "config token=abcd1234secret here"}
	if _, err := c.Generate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "abcd1234secret") || strings.Contains(string(b), "zzsecretvalue") {
		t.Fatalf("secret written to cassette: %s", b)
	}
	// Replay still finds the entry by the unredacted request hash.
	r, err := NewCassetteOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Generate(context.Background(), req); err != nil {
		t.Fatalf("replay after redaction: %v", err)
	}
}

type fakeSecretProvider struct{}

func (fakeSecretProvider) Name() string { return "fake" }
func (fakeSecretProvider) Generate(ctx context.Context, req Request) (Response, error) {
	return Response{Text: `{"note":"password=zzsecretvalue"}`}, nil
}

func TestRedactKeepsIdentifiers(t *testing.T) {
	line := "\t\tPasswd: s.Password,"
	out, n := RedactValues(line)
	if n != 1 || !strings.Contains(out, "Passwd: [REDACTED]") {
		t.Fatalf("got %q n=%d", out, n)
	}
	if HasHighConfidenceSecret(line) {
		t.Fatal("struct field treated as a credential")
	}
	if !HasHighConfidenceSecret("key AKIAABCDEFGHIJKLMNOP here") || !HasHighConfidenceSecret("-----BEGIN RSA PRIVATE KEY-----") {
		t.Fatal("credential not detected")
	}
}
