package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// mcpClient is a minimal stdio JSON-RPC client for `redline mcp`.
type mcpClient struct {
	t   *testing.T
	in  io.WriteCloser
	out *bufio.Reader
	id  int
}

func (c *mcpClient) call(method string, params any) map[string]any {
	c.t.Helper()
	c.id++
	req := map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method}
	if params != nil {
		req["params"] = params
	}
	b, _ := json.Marshal(req)
	if _, err := c.in.Write(append(b, '\n')); err != nil {
		c.t.Fatal(err)
	}
	line, err := c.out.ReadBytes('\n')
	if err != nil {
		c.t.Fatalf("read response to %s: %v", method, err)
	}
	var resp map[string]any
	if err := json.Unmarshal(line, &resp); err != nil {
		c.t.Fatalf("non-JSON on stdout: %q", line)
	}
	if fmt.Sprint(resp["id"]) != fmt.Sprint(c.id) {
		c.t.Fatalf("id mismatch: %v", resp)
	}
	return resp
}

func (c *mcpClient) notify(method string) {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method})
	c.in.Write(append(b, '\n'))
}

// tool calls a tool and returns its structuredContent (or text) and isError.
func (c *mcpClient) tool(name string, args map[string]any) (map[string]any, bool, string) {
	c.t.Helper()
	r := c.call("tools/call", map[string]any{"name": name, "arguments": args})
	if r["error"] != nil {
		c.t.Fatalf("%s: rpc error %v", name, r["error"])
	}
	res := r["result"].(map[string]any)
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	sc, _ := res["structuredContent"].(map[string]any)
	return sc, res["isError"] == true, text
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if info.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
}

// TestMCPServerStdio drives the real `redline mcp` binary over stdio:
// handshake, tools/list, status/findings/replay_url against a recorded run
// directory (testdata/mcp-runs, copied from a real retrystorm run), check
// against an in-process HTTP target, and start against a target whose image
// cannot be pulled (a real `redline run` that reports its id, then fails).
func TestMCPServerStdio(t *testing.T) {
	if testing.Short() {
		t.Skip("real-time test: needs a quiet host; run `make test-realtime`")
	}
	if testing.Short() {
		t.Skip("builds binaries and runs rl-load")
	}
	bin := t.TempDir()
	for _, b := range [][2]string{{"redline", "."}, {"rl-load", "../rl-load"}} {
		if out, err := exec.Command("go", "build", "-o", filepath.Join(bin, b[0]), b[1]).CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", b[0], err, out)
		}
	}
	runs := t.TempDir()
	copyTree(t, "testdata/mcp-runs", runs)
	work := t.TempDir()

	cmd := exec.Command(filepath.Join(bin, "redline"), "mcp", "--runs-dir", runs, "--llm", "none")
	cmd.Dir = work
	in, _ := cmd.StdinPipe()
	outp, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { in.Close(); cmd.Wait() }()
	c := &mcpClient{t: t, in: in, out: bufio.NewReader(outp)}

	init := c.call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "0"}})
	if init["result"].(map[string]any)["serverInfo"].(map[string]any)["name"] != "redline" {
		t.Fatalf("initialize: %v", init)
	}
	c.notify("notifications/initialized")
	tools := c.call("tools/list", nil)["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 5 {
		t.Fatalf("want 5 tools, got %d", len(tools))
	}

	const inv = "inv_20261130083111_16762"
	st, isErr, text := c.tool("redline_status", map[string]any{"investigation_id": inv})
	if isErr || st["state"] != "DONE" || st["id"] != inv {
		t.Fatalf("status: %v %s", st, text)
	}
	fs, isErr, text := c.tool("redline_findings", map[string]any{"investigation_id": inv})
	if isErr || !strings.Contains(text, "find_"+inv) || !strings.Contains(text, "METASTABLE_LOAD_RECOVERABLE") || len(fs["findings"].([]any)) != 1 {
		t.Fatalf("findings: %s", text)
	}
	ru, isErr, text := c.tool("redline_replay_url", map[string]any{"finding_id": "find_" + inv})
	if isErr {
		t.Fatalf("replay_url: %s", text)
	}
	u, _ := url.Parse(ru["url"].(string))
	if u.Scheme != "file" {
		t.Fatalf("replay url %v", ru)
	}
	if _, err := os.Stat(u.Path); err != nil {
		t.Fatalf("replay bundle path does not exist: %v", err)
	}
	if _, isErr, _ := c.tool("redline_status", map[string]any{"investigation_id": "../../etc"}); !isErr {
		t.Fatal("path traversal id must be refused")
	}
	if _, isErr, _ := c.tool("redline_status", map[string]any{"investigation_id": "inv_nope"}); !isErr {
		t.Fatal("unknown investigation must be an error")
	}

	// check: missing file fails closed; a healthy target passes.
	ck, _, _ := c.tool("redline_check", map[string]any{"scenarios_path": filepath.Join(work, "missing.yaml")})
	if ck["ok"] != false {
		t.Fatalf("check on a missing file must fail: %v", ck)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer srv.Close()
	sp := filepath.Join(work, "scenarios.yaml")
	os.WriteFile(sp, []byte("scenarios:\n  - name: mcp\n    target: "+srv.URL+"\n    expect_verdict: STABLE\n    baseline_rps: 40\n    load: 1.5\n    edge_lever: load\n    edge_redline: 3.0\n"), 0o644)
	ck, _, text = c.tool("redline_check", map[string]any{"scenarios_path": sp})
	if ck["ok"] != true || !strings.Contains(ck["summary"].(string), "## redline check: PASS") {
		t.Fatalf("check: %s", text)
	}

	// start: a real detached `redline run` against a target that cannot come up.
	tgt := filepath.Join(work, "badtarget")
	os.MkdirAll(tgt, 0o755)
	os.WriteFile(filepath.Join(tgt, "target.yaml"), []byte("name: mcpbad\nentry: edge\nport: 8080\ntraffic:\n  baseline_rps: 10\n  slo_ms: 500\n"), 0o644)
	os.WriteFile(filepath.Join(tgt, "compose.yaml"), []byte("services:\n  edge:\n    image: redline-does-not-exist-mcptest:none\n    pull_policy: never\n"), 0o644)
	sr, isErr, text := c.tool("redline_start", map[string]any{"target": tgt, "profile": "fast", "budget": map[string]any{"runs": 3, "tokens": 5000}})
	if isErr {
		t.Fatalf("start: %s", text)
	}
	id, _ := sr["investigation_id"].(string)
	if !strings.HasPrefix(id, "inv_") {
		t.Fatalf("start returned %q, want a real investigation id", id)
	}
	if _, err := os.Stat(filepath.Join(runs, id, "state.db")); err != nil {
		t.Fatalf("started run has no state.db: %v", err)
	}
	deadline := time.Now().Add(3 * time.Minute)
	for {
		st, _, text := c.tool("redline_status", map[string]any{"investigation_id": id})
		if st["done"] == true {
			if st["state"] != "FAILED" {
				t.Fatalf("expected the unbootable target to fail, got %s", text)
			}
			t.Logf("started run %s ended in %v", id, st["state"])
			// The MCP budget reached `redline run --budget` and was recorded.
			b, err := os.ReadFile(filepath.Join(runs, id, "budget.json"))
			if err != nil || !strings.Contains(string(b), `"runs": 3`) || !strings.Contains(string(b), `"tokens": 5000`) {
				t.Fatalf("budget not passed through: %s %v", b, err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s did not finish: %s", id, text)
		}
		time.Sleep(time.Second)
	}
	if _, isErr, _ := c.tool("redline_start", map[string]any{"target": "https://example.invalid"}); !isErr {
		t.Fatal("URL target without ownership proof must be refused")
	}
}

// TestMCPDocConfig launches every MCP config block in docs/MCP.md exactly as
// a client would (command plus args, with /ABS/PATH/redline mapped to a temp
// build) and completes the initialize and tools/list handshake.
func TestMCPDocConfig(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	doc, err := os.ReadFile("../../docs/MCP.md")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "bin"), 0o755)
	if out, err := exec.Command("go", "build", "-o", filepath.Join(root, "bin", "redline"), ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	blocks := strings.Split(string(doc), "```json\n")[1:]
	if len(blocks) < 2 {
		t.Fatalf("expected Claude Code and Claude Desktop config blocks, found %d", len(blocks))
	}
	for i, blk := range blocks {
		raw := strings.ReplaceAll(strings.SplitN(blk, "```", 2)[0], "/ABS/PATH/redline", root)
		var cfg struct {
			MCPServers map[string]struct {
				Command string   `json:"command"`
				Args    []string `json:"args"`
			} `json:"mcpServers"`
		}
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			t.Fatalf("block %d is not valid JSON: %v", i, err)
		}
		srv, ok := cfg.MCPServers["redline"]
		if !ok {
			t.Fatalf("block %d has no redline server", i)
		}
		cmd := exec.Command(srv.Command, srv.Args...)
		in, _ := cmd.StdinPipe()
		out, _ := cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			t.Fatalf("block %d: start %s: %v", i, srv.Command, err)
		}
		c := &mcpClient{t: t, in: in, out: bufio.NewReader(out)}
		if r := c.call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "doc", "version": "0"}}); r["result"] == nil {
			t.Fatalf("block %d initialize: %v", i, r)
		}
		c.notify("notifications/initialized")
		if n := len(c.call("tools/list", nil)["result"].(map[string]any)["tools"].([]any)); n != 5 {
			t.Fatalf("block %d: %d tools", i, n)
		}
		in.Close()
		cmd.Wait()
	}
}
