package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mohith26/redline/internal/safety"
)

type fakeEngine struct {
	started []string
	reqs    []StartRequest
}

func (f *fakeEngine) Start(ctx context.Context, req StartRequest) (string, error) {
	f.started = append(f.started, req.Target)
	f.reqs = append(f.reqs, req)
	return "inv_test", nil
}
func (*fakeEngine) Status(ctx context.Context, invID string) (any, error) {
	return map[string]any{"state": "TEST"}, nil
}
func (*fakeEngine) Findings(ctx context.Context, invID string) (any, error) { return []any{}, nil }
func (*fakeEngine) ReplayURL(ctx context.Context, findingID string) (string, error) {
	return "", errors.New("no replay for " + findingID)
}
func (*fakeEngine) Check(ctx context.Context, scenariosPath string) (any, error) {
	return map[string]any{"ok": true}, nil
}

func roundTrip(t *testing.T, s *Server, lines ...string) []Response {
	t.Helper()
	var out bytes.Buffer
	if err := s.Serve(context.Background(), strings.NewReader(strings.Join(lines, "\n")+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	var rs []Response
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		var r Response
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("bad response line %q", sc.Text())
		}
		rs = append(rs, r)
	}
	return rs
}

func TestMCPHandshakeAndList(t *testing.T) {
	s := NewServer()
	Wire(s, &fakeEngine{})
	rs := roundTrip(t, s,
		`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if len(rs) != 3 {
		t.Fatalf("want 3 responses (notification gets none), got %d", len(rs))
	}
	init, _ := rs[0].Result.(map[string]any)
	if init["protocolVersion"] != "2025-06-18" || init["capabilities"] == nil {
		t.Fatalf("initialize: %+v", init)
	}
	b, _ := json.Marshal(rs[1].Result)
	for _, name := range []string{"redline_start", "redline_status", "redline_findings", "redline_replay_url", "redline_check", "inputSchema"} {
		if !strings.Contains(string(b), name) {
			t.Errorf("tools/list missing %s: %s", name, b)
		}
	}
}

func TestMCPToolsCallContent(t *testing.T) {
	s := NewServer()
	Wire(s, &fakeEngine{})
	rs := roundTrip(t, s,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"redline_start","arguments":{"target":"bench/targets/mailgate","profile":"fast","budget":30}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"redline_replay_url","arguments":{"finding_id":"x"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"nope","arguments":{}}}`)
	res, _ := rs[0].Result.(map[string]any)
	sc, _ := res["structuredContent"].(map[string]any)
	if res["isError"] != false || sc["investigation_id"] != "inv_test" {
		t.Fatalf("start: %+v", res)
	}
	res, _ = rs[1].Result.(map[string]any)
	if res["isError"] != true {
		t.Fatalf("tool error must be isError result: %+v", rs[1])
	}
	if rs[2].Error == nil {
		t.Fatal("unknown tool must be a JSON-RPC error")
	}
}

type noTXT struct{}

func (noTXT) LookupTXT(ctx context.Context, name string) ([]string, error) {
	return nil, errors.New("nx")
}

func TestMCPStartURLModeNeedsOwnership(t *testing.T) {
	tok, _ := safety.NewChallengeToken()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(tok)) }))
	defer srv.Close()
	fe := &fakeEngine{}
	s := NewServer()
	WireWithVerifier(s, fe, safety.Verifier{Resolver: noTXT{}, Client: srv.Client()})
	call := func(args string) map[string]any {
		rs := roundTrip(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"redline_start","arguments":`+args+`}}`)
		m, _ := rs[0].Result.(map[string]any)
		return m
	}
	if r := call(`{"target":"` + srv.URL + `"}`); r["isError"] != true {
		t.Fatalf("URL target without token must be refused: %+v", r)
	}
	if r := call(`{"target":"` + srv.URL + `","ownership_token":"redline-wrongwrongwrongwrong"}`); r["isError"] != true {
		t.Fatalf("wrong token must be refused: %+v", r)
	}
	if r := call(`{"target":"` + srv.URL + `","ownership_token":"` + tok + `","max_rps":200}`); r["isError"] != true {
		t.Fatalf("max_rps 200 without i_own_this must be refused: %+v", r)
	}
	if len(fe.started) != 0 {
		t.Fatalf("engine started on refused calls: %v", fe.started)
	}
	if r := call(`{"target":"` + srv.URL + `","ownership_token":"` + tok + `"}`); r["isError"] != false {
		t.Fatalf("proven URL target should reach the engine: %+v", r)
	}
}

func TestStartPassesBudget(t *testing.T) {
	cases := []struct {
		args string
		want Budget
	}{
		{`{"target":"/x","budget":7}`, Budget{Runs: 7}},
		{`{"target":"/x","budget":"runs=3,tokens=9000"}`, Budget{Runs: 3, Tokens: 9000}},
		{`{"target":"/x","budget":{"runs":4,"tokens":123}}`, Budget{Runs: 4, Tokens: 123}},
		{`{"target":"/x","budget_runs":5,"budget_tokens":6}`, Budget{Runs: 5, Tokens: 6}},
		{`{"target":"/x"}`, Budget{}},
	}
	for _, c := range cases {
		f := &fakeEngine{}
		s := NewServer()
		Wire(s, f)
		rs := roundTrip(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"redline_start","arguments":`+c.args+`}}`)
		if len(rs) != 1 || len(f.reqs) != 1 {
			t.Fatalf("%s: responses=%d starts=%d", c.args, len(rs), len(f.reqs))
		}
		if f.reqs[0].Budget != c.want {
			t.Fatalf("%s: budget=%+v want %+v", c.args, f.reqs[0].Budget, c.want)
		}
	}
	if got := (Budget{Runs: 3, Tokens: 9}).String(); got != "runs=3,tokens=9" {
		t.Fatalf("String()=%q", got)
	}
	f := &fakeEngine{}
	s := NewServer()
	Wire(s, f)
	roundTrip(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"redline_start","arguments":{"target":"/x","budget":{"runz":1}}}}`)
	if len(f.reqs) != 0 {
		t.Fatal("unknown budget key must be refused before Start")
	}
}
