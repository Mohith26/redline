// Package replay reads and writes Redline replay bundles.
// The on-disk format is JSON matching schemas/replay.schema.json,
// optionally gzipped. Bundles are the input to the web app's replay mode.
package replay

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"

	"github.com/Mohith26/redline/schemas"
)

// Node is a vertex in the topology.
type Node struct {
	ID      string  `json:"id"`
	Service string  `json:"service"`
	Role    string  `json:"role"`
	X       float64 `json:"x,omitempty"`
	Y       float64 `json:"y,omitempty"`
}

// Edge is a directed link between two nodes.
type Edge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Proto string `json:"proto,omitempty"`
}

// Topology is the static layout of nodes and edges.
type Topology struct {
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
}

// NodeState is per-tick state for a single node.
// Fields use pointers so zero values survive JSON round-trip
// as "unset" and schema additionalProperties:false stays happy.
type NodeState struct {
	State    string   `json:"state,omitempty"`
	CPU      *float64 `json:"cpu,omitempty"`
	Inflight *int     `json:"inflight,omitempty"`
}

// EdgeState is per-tick state for a single edge, keyed by "from->to".
type EdgeState struct {
	Flow      *float64 `json:"flow,omitempty"`
	LatencyMS *float64 `json:"latency_ms,omitempty"`
	ErrPct    *float64 `json:"err_pct,omitempty"`
}

// Frame is one tick of simulation state.
type Frame struct {
	T     float64              `json:"t"`
	Nodes map[string]NodeState `json:"nodes"`
	Edges map[string]EdgeState `json:"edges"`
}

// Event marks something interesting at a point in time
// (cache flush, trigger on, trigger off, etc).
type Event struct {
	T        float64 `json:"t"`
	Kind     string  `json:"kind"`
	BandEndT float64 `json:"band_end_t,omitempty"`
	Label    string  `json:"label,omitempty"`
}

// Bundle is the full recorded investigation.
type Bundle struct {
	Version  int         `json:"version"`
	RunID    string      `json:"run_id"`
	Topology Topology    `json:"topology"`
	TickHz   float64     `json:"tick_hz"`
	Frames   []Frame     `json:"frames"`
	Goodput  [][]float64 `json:"goodput"`
	Events   []Event     `json:"events"`
}

// Write serialises b as gzipped JSON to w. Writing JSON is a separate
// WriteJSON for the readers that cannot handle gzip (tests, inspectors).
func Write(w io.Writer, b *Bundle) error {
	if err := validate(b); err != nil {
		return fmt.Errorf("replay: validate before write: %w", err)
	}
	gz := gzip.NewWriter(w)
	defer gz.Close()
	enc := json.NewEncoder(gz)
	if err := enc.Encode(b); err != nil {
		return fmt.Errorf("replay: encode: %w", err)
	}
	return gz.Close()
}

// WriteJSON writes the bundle as raw JSON (no gzip) for debugging.
func WriteJSON(w io.Writer, b *Bundle) error {
	if err := validate(b); err != nil {
		return fmt.Errorf("replay: validate before write: %w", err)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(b)
}

// Load reads a bundle from r. It auto-detects gzip vs raw JSON by
// peeking the first two bytes (gzip magic 0x1f 0x8b).
// It validates the result against the schema.
func Load(r io.Reader) (*Bundle, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("replay: read: %w", err)
	}
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("replay: gunzip: %w", err)
		}
		defer gz.Close()
		raw, err = io.ReadAll(gz)
		if err != nil {
			return nil, fmt.Errorf("replay: gunzip read: %w", err)
		}
	}
	var b Bundle
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, fmt.Errorf("replay: decode: %w", err)
	}
	v, err := schemas.Get()
	if err != nil {
		return nil, fmt.Errorf("replay: schema init: %w", err)
	}
	if err := v.ValidateJSON(schemas.KindReplay, raw); err != nil {
		return nil, fmt.Errorf("replay: schema validate: %w", err)
	}
	return &b, nil
}

// validate marshals the bundle and runs the JSON Schema validator.
// We go through JSON (not a struct validator) so the writer and the
// reader share the same acceptance criteria.
func validate(b *Bundle) error {
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	v, err := schemas.Get()
	if err != nil {
		return err
	}
	return v.ValidateJSON(schemas.KindReplay, raw)
}
