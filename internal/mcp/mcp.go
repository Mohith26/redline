// Package mcp is a minimal Model Context Protocol server over stdio
// (newline-delimited JSON-RPC 2.0), enough for Claude Code and Claude
// Desktop: initialize, notifications, ping, tools/list (with input schemas),
// and tools/call (results as MCP text content). Spec Section 18.2.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/Mohith26/redline/internal/safety"
)

// ProtocolVersion is the MCP revision this server speaks.
const ProtocolVersion = "2025-06-18"

// Request is a JSON-RPC 2.0 request or notification (no ID).
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response is a JSON-RPC 2.0 response.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError is a JSON-RPC error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// Tool handles one tools/call.
type Tool func(ctx context.Context, args json.RawMessage) (any, error)

// ToolSpec describes a tool for tools/list.
type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema"`
}

type entry struct {
	spec ToolSpec
	fn   Tool
}

// Server is the stdio MCP server.
type Server struct {
	mu    sync.Mutex
	tools map[string]entry
	wmu   sync.Mutex
}

// NewServer returns an empty server.
func NewServer() *Server { return &Server{tools: map[string]entry{}} }

// Register adds a tool with an empty object schema.
func (s *Server) Register(name string, t Tool) {
	s.RegisterTool(ToolSpec{Name: name}, t)
}

// RegisterTool adds a tool with a description and JSON schema.
func (s *Server) RegisterTool(spec ToolSpec, t Tool) {
	if spec.InputSchema == nil {
		spec.InputSchema = map[string]any{"type": "object"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tools[spec.Name] = entry{spec: spec, fn: t}
}

// Serve reads newline-delimited JSON-RPC messages from r until EOF.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	br := bufio.NewReaderSize(r, 1<<16)
	for {
		line, err := br.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			var req Request
			if jerr := json.Unmarshal(line, &req); jerr != nil {
				s.writeErr(w, nil, -32700, "parse error")
			} else {
				s.handleOne(ctx, w, req)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func (s *Server) handleOne(ctx context.Context, w io.Writer, req Request) {
	isNotification := len(req.ID) == 0 || string(req.ID) == "null"
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		v := ProtocolVersion
		if p.ProtocolVersion != "" {
			v = p.ProtocolVersion // echo the client's revision; the subset used is stable across revisions
		}
		s.writeResult(w, req.ID, map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "redline", "version": "0.1"},
		})
	case "ping":
		s.writeResult(w, req.ID, map[string]any{})
	case "tools/list":
		s.writeResult(w, req.ID, map[string]any{"tools": s.list()})
	case "tools/call":
		var call struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &call); err != nil {
			s.writeErr(w, req.ID, -32602, "invalid params")
			return
		}
		s.mu.Lock()
		t, ok := s.tools[call.Name]
		s.mu.Unlock()
		if !ok {
			s.writeErr(w, req.ID, -32602, "no such tool: "+call.Name)
			return
		}
		args := call.Arguments
		if len(args) == 0 || string(args) == "null" {
			args = json.RawMessage("{}")
		}
		out, err := t.fn(ctx, args)
		if err != nil {
			// Tool failures are results with isError, per MCP.
			s.writeResult(w, req.ID, map[string]any{
				"content": []map[string]any{{"type": "text", "text": err.Error()}},
				"isError": true,
			})
			return
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		res := map[string]any{
			"content": []map[string]any{{"type": "text", "text": string(b)}},
			"isError": false,
		}
		if _, isObj := out.(map[string]any); isObj {
			res["structuredContent"] = out
		}
		s.writeResult(w, req.ID, res)
	default:
		if isNotification || strings.HasPrefix(req.Method, "notifications/") {
			return // notifications get no response
		}
		s.writeErr(w, req.ID, -32601, "method not found: "+req.Method)
	}
}

func (s *Server) list() []ToolSpec {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ToolSpec, 0, len(s.tools))
	for _, e := range s.tools {
		out = append(out, e.spec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (s *Server) write(w io.Writer, r Response) {
	b, _ := json.Marshal(r)
	s.wmu.Lock()
	defer s.wmu.Unlock()
	w.Write(append(b, '\n'))
}

func (s *Server) writeResult(w io.Writer, id json.RawMessage, result any) {
	s.write(w, Response{JSONRPC: "2.0", ID: id, Result: result})
}

func (s *Server) writeErr(w io.Writer, id json.RawMessage, code int, msg string) {
	s.write(w, Response{JSONRPC: "2.0", ID: id, Error: &RPCError{Code: code, Message: msg}})
}

// Engine is what the 5 Redline tools call.
type Engine interface {
	Start(ctx context.Context, req StartRequest) (string, error)
	Status(ctx context.Context, invID string) (any, error)
	Findings(ctx context.Context, invID string) (any, error)
	ReplayURL(ctx context.Context, findingID string) (string, error)
	Check(ctx context.Context, scenariosPath string) (any, error)
}

// Budget is redline_start's budget: experiment runs and LLM tokens. Zero
// means "use the redline run default".
type Budget struct {
	Runs   int `json:"runs"`
	Tokens int `json:"tokens"`
}

// String renders the budget as the `redline run --budget` value, or "" when
// nothing is set.
func (b Budget) String() string {
	var parts []string
	if b.Runs > 0 {
		parts = append(parts, fmt.Sprintf("runs=%d", b.Runs))
	}
	if b.Tokens > 0 {
		parts = append(parts, fmt.Sprintf("tokens=%d", b.Tokens))
	}
	return strings.Join(parts, ",")
}

// StartRequest is everything redline_start passes to the engine.
type StartRequest struct {
	Target  string
	Profile string
	Budget  Budget
	URL     URLModeArgs
}

// parseBudgetArg accepts an integer (runs), a "runs=N,tokens=M" string, or
// an object {"runs": N, "tokens": M}.
func parseBudgetArg(raw json.RawMessage) (Budget, error) {
	var b Budget
	if len(raw) == 0 || string(raw) == "null" {
		return b, nil
	}
	var n float64
	if err := json.Unmarshal(raw, &n); err == nil {
		if n < 0 || n != float64(int(n)) {
			return b, fmt.Errorf("budget %v: runs must be a non-negative integer", n)
		}
		b.Runs = int(n)
		return b, nil
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		for _, part := range strings.Split(str, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			k, v, ok := strings.Cut(part, "=")
			x, err := strconv.Atoi(strings.TrimSpace(v))
			if !ok || err != nil || x < 0 {
				return b, fmt.Errorf("budget %q: expected runs=N,tokens=M", str)
			}
			switch strings.TrimSpace(k) {
			case "runs":
				b.Runs = x
			case "tokens", "llm_tokens":
				b.Tokens = x
			default:
				return b, fmt.Errorf("budget %q: unknown key %q", str, k)
			}
		}
		return b, nil
	}
	var obj struct {
		Runs      *int `json:"runs"`
		Tokens    *int `json:"tokens"`
		LLMTokens *int `json:"llm_tokens"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&obj); err != nil {
		return b, fmt.Errorf("budget: %v", err)
	}
	if obj.Runs != nil {
		b.Runs = *obj.Runs
	}
	if obj.LLMTokens != nil {
		b.Tokens = *obj.LLMTokens
	}
	if obj.Tokens != nil {
		b.Tokens = *obj.Tokens
	}
	if b.Runs < 0 || b.Tokens < 0 {
		return b, errors.New("budget values must be non-negative")
	}
	return b, nil
}

// URLModeArgs are the redline_start fields that apply only to URL targets.
type URLModeArgs struct {
	OwnershipToken string  `json:"ownership_token"`
	MaxRPS         float64 `json:"max_rps"`
	IOwnThis       bool    `json:"i_own_this"`
}

// CheckURLMode applies the Section 6.5 restrictions to a URL target exactly
// as the CLI does: caps must resolve and ownership must be proven. It is a
// no-op for non-URL targets.
func CheckURLMode(ctx context.Context, target string, a URLModeArgs, v safety.Verifier) error {
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil
	}
	if _, err := safety.ResolveLimits(a.MaxRPS, a.IOwnThis); err != nil {
		return err
	}
	if a.OwnershipToken == "" {
		tok, _ := safety.NewChallengeToken()
		return fmt.Errorf("URL mode needs proof of ownership; pass ownership_token after publishing it:\n%s", safety.ChallengeInstructions(u.Host, tok))
	}
	_, err = safety.VerifyOwnership(ctx, u.Host, a.OwnershipToken, v)
	return err
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func objSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func decode(args json.RawMessage, v any) error {
	if err := json.Unmarshal(args, v); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

// Wire registers the 5 Section 18.2 tools on s, backed by e. URL targets
// pass through CheckURLMode (with verifier v) before e.Start is called.
func Wire(s *Server, e Engine) { WireWithVerifier(s, e, safety.Verifier{}) }

// WireWithVerifier is Wire with an explicit ownership verifier (tests).
func WireWithVerifier(s *Server, e Engine, v safety.Verifier) {
	s.RegisterTool(ToolSpec{
		Name:        "redline_start",
		Description: "Start a Redline investigation (detached `redline run`). Returns the investigation id. URL targets need an ownership_token (Section 6.5).",
		InputSchema: objSchema(map[string]any{
			"target":  strProp("absolute path of a target directory, or an owned https URL"),
			"profile": map[string]any{"type": "string", "enum": []string{"fast", "standard"}, "description": "experiment profile (default fast)"},
			"budget": map[string]any{
				"description": "experiment run budget (integer), or {\"runs\": N, \"tokens\": M}, or \"runs=N,tokens=M\"; passed to redline run --budget",
				"oneOf": []any{
					map[string]any{"type": "integer", "minimum": 0},
					map[string]any{"type": "string"},
					map[string]any{"type": "object", "properties": map[string]any{
						"runs": map[string]any{"type": "integer", "minimum": 0}, "tokens": map[string]any{"type": "integer", "minimum": 0}}},
				},
			},
			"budget_runs":     map[string]any{"type": "integer", "description": "alias of budget.runs"},
			"budget_tokens":   map[string]any{"type": "integer", "description": "alias of budget.tokens (LLM token cap)"},
			"ownership_token": strProp("URL mode only: the challenge token published at the target"),
			"max_rps":         map[string]any{"type": "number", "description": "URL mode only: raise the 50 RPS cap (max 500, needs i_own_this)"},
			"i_own_this":      map[string]any{"type": "boolean"},
		}, "target"),
	}, func(ctx context.Context, args json.RawMessage) (any, error) {
		var a struct {
			Target       string          `json:"target"`
			Profile      string          `json:"profile"`
			Budget       json.RawMessage `json:"budget"`
			BudgetRuns   int             `json:"budget_runs"`
			BudgetTokens int             `json:"budget_tokens"`
			URLModeArgs
		}
		if err := decode(args, &a); err != nil {
			return nil, err
		}
		if a.Target == "" {
			return nil, errors.New("target is required")
		}
		if a.Profile == "" {
			a.Profile = "fast"
		}
		b, err := parseBudgetArg(a.Budget)
		if err != nil {
			return nil, err
		}
		if b.Runs == 0 {
			b.Runs = a.BudgetRuns
		}
		if b.Tokens == 0 {
			b.Tokens = a.BudgetTokens
		}
		if err := CheckURLMode(ctx, a.Target, a.URLModeArgs, v); err != nil {
			return nil, err
		}
		id, err := e.Start(ctx, StartRequest{Target: a.Target, Profile: a.Profile, Budget: b, URL: a.URLModeArgs})
		if err != nil {
			return nil, err
		}
		return map[string]any{"investigation_id": id}, nil
	})
	invSchema := objSchema(map[string]any{"investigation_id": strProp("id returned by redline_start")}, "investigation_id")
	s.RegisterTool(ToolSpec{Name: "redline_status", Description: "State of an investigation (orchestrator state, lease, last steps).", InputSchema: invSchema},
		func(ctx context.Context, args json.RawMessage) (any, error) {
			var a struct {
				InvestigationID string `json:"investigation_id"`
			}
			if err := decode(args, &a); err != nil {
				return nil, err
			}
			return e.Status(ctx, a.InvestigationID)
		})
	s.RegisterTool(ToolSpec{Name: "redline_findings", Description: "Findings recorded by an investigation.", InputSchema: invSchema},
		func(ctx context.Context, args json.RawMessage) (any, error) {
			var a struct {
				InvestigationID string `json:"investigation_id"`
			}
			if err := decode(args, &a); err != nil {
				return nil, err
			}
			f, err := e.Findings(ctx, a.InvestigationID)
			if err != nil {
				return nil, err
			}
			return map[string]any{"investigation_id": a.InvestigationID, "findings": f}, nil
		})
	s.RegisterTool(ToolSpec{Name: "redline_replay_url", Description: "Location of a finding's replay bundle.",
		InputSchema: objSchema(map[string]any{"finding_id": strProp("finding id from redline_findings")}, "finding_id")},
		func(ctx context.Context, args json.RawMessage) (any, error) {
			var a struct {
				FindingID string `json:"finding_id"`
			}
			if err := decode(args, &a); err != nil {
				return nil, err
			}
			u, err := e.ReplayURL(ctx, a.FindingID)
			if err != nil {
				return nil, err
			}
			return map[string]any{"url": u}, nil
		})
	s.RegisterTool(ToolSpec{Name: "redline_check", Description: "Run `redline check` on a scenarios file (CI gate, Section 18.1). Returns pass/fail and the markdown summary.",
		InputSchema: objSchema(map[string]any{"scenarios_path": strProp("path to .redline/scenarios.yaml")}, "scenarios_path")},
		func(ctx context.Context, args json.RawMessage) (any, error) {
			var a struct {
				ScenariosPath string `json:"scenarios_path"`
			}
			if err := decode(args, &a); err != nil {
				return nil, err
			}
			return e.Check(ctx, a.ScenariosPath)
		})
}
