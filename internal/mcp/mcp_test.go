package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// fakeEngine implements Engine for tests.
type fakeEngine struct{}

func (fakeEngine) Start(ctx context.Context, target, profile string, budget int) (string, error) {
	return "inv_test", nil
}
func (fakeEngine) Status(ctx context.Context, invID string) (any, error) {
	return map[string]any{"state": "TEST"}, nil
}
func (fakeEngine) Findings(ctx context.Context, invID string) (any, error) {
	return []any{}, nil
}
func (fakeEngine) ReplayURL(ctx context.Context, findingID string) (string, error) {
	return "http://localhost:7070/replay/" + findingID, nil
}
func (fakeEngine) Check(ctx context.Context, scenariosPath string) (any, error) {
	return map[string]any{"ok": true}, nil
}

func TestServerToolsList(t *testing.T) {
	s := NewServer()
	Wire(s, fakeEngine{})
	in := bytes.NewReader([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n"))
	var out bytes.Buffer
	if err := s.Serve(context.Background(), in, &out); err != nil { t.Fatal(err) }
	if !strings.Contains(out.String(), "redline_start") {
		t.Fatalf("tools/list missing: %s", out.String())
	}
}

func TestServerToolsCall(t *testing.T) {
	s := NewServer()
	Wire(s, fakeEngine{})
	in := bytes.NewReader([]byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"redline_start","arguments":{"target":"bench/targets/mailgate","profile":"fast","budget_runs":30}}}` + "\n"))
	var out bytes.Buffer
	if err := s.Serve(context.Background(), in, &out); err != nil { t.Fatal(err) }
	var r Response
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &r); err != nil { t.Fatalf("resp parse: %v, raw=%s", err, out.String()) }
	if r.Error != nil { t.Fatalf("got error: %+v", r.Error) }
	res, _ := r.Result.(map[string]any)
	if res["investigation_id"] != "inv_test" { t.Fatalf("bad result: %+v", res) }
}

func TestServerUnknownTool(t *testing.T) {
	s := NewServer()
	Wire(s, fakeEngine{})
	in := bytes.NewReader([]byte(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"nope","arguments":{}}}` + "\n"))
	var out bytes.Buffer
	if err := s.Serve(context.Background(), in, &out); err != nil { t.Fatal(err) }
	var r Response
	_ = json.Unmarshal(bytes.TrimSpace(out.Bytes()), &r)
	if r.Error == nil { t.Fatal("expected error") }
}
