// Package mcp implements Redline's Model Context Protocol server.
//
// MCP exposes 5 tools (spec Section 18.2):
//   redline_start(target, profile, budget)
//   redline_status(investigation_id)
//   redline_findings(investigation_id)
//   redline_replay_url(finding_id)
//   redline_check(scenarios_path)
//
// This is a minimal JSON-RPC-over-stdio implementation. It does not depend on
// an external MCP library; the protocol surface used here is intentionally
// small so the server can be consumed by Claude Desktop and Claude Code with
// a one-line config.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// Request is a minimal JSON-RPC 2.0 request.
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

// RPCError is the error shape.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// Tool is the handler signature.
type Tool func(ctx context.Context, args json.RawMessage) (any, error)

// Server wires tool handlers.
type Server struct {
	mu    sync.Mutex
	tools map[string]Tool
}

// NewServer constructs an empty server.
func NewServer() *Server { return &Server{tools: map[string]Tool{}} }

// Register binds name -> handler.
func (s *Server) Register(name string, t Tool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tools[name] = t
}

// Serve reads JSON-RPC lines from r and writes responses to w until r is closed.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if len(line) == 1 { // empty line
			continue
		}
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			s.writeErr(w, nil, -32700, "parse error")
			continue
		}
		if req.JSONRPC == "" {
			req.JSONRPC = "2.0"
		}
		s.handleOne(ctx, w, req)
	}
}

func (s *Server) handleOne(ctx context.Context, w io.Writer, req Request) {
	if req.Method == "tools/list" {
		s.writeResult(w, req.ID, s.list())
		return
	}
	if req.Method == "tools/call" {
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
			s.writeErr(w, req.ID, -32601, "no such tool: "+call.Name)
			return
		}
		out, err := t(ctx, call.Arguments)
		if err != nil {
			s.writeErr(w, req.ID, -32000, err.Error())
			return
		}
		s.writeResult(w, req.ID, out)
		return
	}
	s.writeErr(w, req.ID, -32601, "method not found: "+req.Method)
}

func (s *Server) list() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]map[string]any, 0, len(s.tools))
	for name := range s.tools {
		out = append(out, map[string]any{"name": name})
	}
	return out
}

func (s *Server) writeResult(w io.Writer, id json.RawMessage, result any) {
	b, _ := json.Marshal(Response{JSONRPC: "2.0", ID: id, Result: result})
	w.Write(b)
	w.Write([]byte("\n"))
}

func (s *Server) writeErr(w io.Writer, id json.RawMessage, code int, msg string) {
	b, _ := json.Marshal(Response{JSONRPC: "2.0", ID: id, Error: &RPCError{Code: code, Message: msg}})
	w.Write(b)
	w.Write([]byte("\n"))
}

// DefaultTools returns the Redline tool handlers wired to an engine (interface).
// Callers compose with their real backend; here we only define signatures.
type Engine interface {
	Start(ctx context.Context, target, profile string, budgetRuns int) (string, error)
	Status(ctx context.Context, invID string) (any, error)
	Findings(ctx context.Context, invID string) (any, error)
	ReplayURL(ctx context.Context, findingID string) (string, error)
	Check(ctx context.Context, scenariosPath string) (any, error)
}

// Wire registers the 5 Redline tools against an Engine.
func Wire(s *Server, e Engine) {
	s.Register("redline_start", func(ctx context.Context, args json.RawMessage) (any, error) {
		var a struct {
			Target     string `json:"target"`
			Profile    string `json:"profile"`
			BudgetRuns int    `json:"budget_runs"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, err
		}
		id, err := e.Start(ctx, a.Target, a.Profile, a.BudgetRuns)
		if err != nil {
			return nil, err
		}
		return map[string]string{"investigation_id": id}, nil
	})
	s.Register("redline_status", func(ctx context.Context, args json.RawMessage) (any, error) {
		var a struct{ InvestigationID string `json:"investigation_id"` }
		if err := json.Unmarshal(args, &a); err != nil { return nil, err }
		return e.Status(ctx, a.InvestigationID)
	})
	s.Register("redline_findings", func(ctx context.Context, args json.RawMessage) (any, error) {
		var a struct{ InvestigationID string `json:"investigation_id"` }
		if err := json.Unmarshal(args, &a); err != nil { return nil, err }
		return e.Findings(ctx, a.InvestigationID)
	})
	s.Register("redline_replay_url", func(ctx context.Context, args json.RawMessage) (any, error) {
		var a struct{ FindingID string `json:"finding_id"` }
		if err := json.Unmarshal(args, &a); err != nil { return nil, err }
		url, err := e.ReplayURL(ctx, a.FindingID)
		if err != nil { return nil, err }
		return map[string]string{"url": url}, nil
	})
	s.Register("redline_check", func(ctx context.Context, args json.RawMessage) (any, error) {
		var a struct{ ScenariosPath string `json:"scenarios_path"` }
		if err := json.Unmarshal(args, &a); err != nil { return nil, err }
		return e.Check(ctx, a.ScenariosPath)
	})
	_ = fmt.Sprintf
}
