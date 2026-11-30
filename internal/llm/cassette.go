package llm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// Cassette records request/response pairs for deterministic replay.
type Cassette struct {
	Path    string
	Mode    string // "replay" | "record"
	inner   Provider
	mu      sync.Mutex
	entries map[string]cassetteEntry
}

type cassetteEntry struct {
	Key      string   `json:"key"`
	Model    string   `json:"model"`
	Temp     float64  `json:"temp"`
	Seed     int      `json:"seed"`
	Format   string   `json:"format,omitempty"`
	System   string   `json:"system,omitempty"`
	User     string   `json:"user"`
	Response Response `json:"response"`
}

// hashRequest computes a stable cache key for a request.
func hashRequest(r Request) string {
	// Normalise: include everything that could change the output.
	norm := struct {
		Model, System, User string
		Temp                float64
		Seed, MaxTokens     int
		FormatJSON          bool
		JSONSchema          string
	}{
		Model: r.Model, System: r.System, User: r.User,
		Temp: r.Temperature, Seed: r.Seed, MaxTokens: r.MaxTokens,
		FormatJSON: r.FormatJSON,
	}
	if r.JSONSchema != nil {
		b, _ := json.Marshal(r.JSONSchema)
		norm.JSONSchema = string(b)
	}
	b, _ := json.Marshal(norm)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// WrapCassette wraps a live provider in a cassette layer in "record" or "replay" mode.
func WrapCassette(inner Provider, path, mode string) (*Cassette, error) {
	c := &Cassette{Path: path, Mode: mode, inner: inner, entries: map[string]cassetteEntry{}}
	if err := c.load(); err != nil {
		return nil, err
	}
	return c, nil
}

// NewCassetteOnly returns a cassette that cannot call out; replay only.
func NewCassetteOnly(path string) (*Cassette, error) {
	c := &Cassette{Path: path, Mode: "replay", inner: nil, entries: map[string]cassetteEntry{}}
	if err := c.load(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Cassette) Name() string { return "cassette:" + filepath.Base(c.Path) }

func (c *Cassette) load() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, err := os.ReadFile(c.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var list []cassetteEntry
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	for _, e := range list {
		c.entries[e.Key] = e
	}
	return nil
}

func (c *Cassette) save() error {
	if err := os.MkdirAll(filepath.Dir(c.Path), 0o755); err != nil {
		return err
	}
	keys := make([]string, 0, len(c.entries))
	for k := range c.entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	list := make([]cassetteEntry, 0, len(keys))
	for _, k := range keys {
		// Constraint 5: redact secret-like text on every cassette write. The
		// key was computed from the unredacted request, so replay still
		// matches.
		e := c.entries[k]
		e.System, e.User, e.Response.Text = Redact(e.System), Redact(e.User), Redact(e.Response.Text)
		list = append(list, e)
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.Path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, c.Path)
}

// Generate implements Provider.
func (c *Cassette) Generate(ctx context.Context, req Request) (Response, error) {
	key := hashRequest(req)
	c.mu.Lock()
	entry, ok := c.entries[key]
	c.mu.Unlock()
	if ok {
		return entry.Response, nil
	}
	switch c.Mode {
	case "replay", "":
		return Response{}, fmt.Errorf("%w (key=%s model=%s)", ErrNoCassette, key[:8], req.Model)
	case "record":
		if c.inner == nil {
			return Response{}, errors.New("cassette record mode requires inner provider")
		}
		resp, err := c.inner.Generate(ctx, req)
		if err != nil {
			return resp, err
		}
		c.mu.Lock()
		format := ""
		if req.FormatJSON {
			format = "json"
		}
		c.entries[key] = cassetteEntry{
			Key: key, Model: req.Model, Temp: req.Temperature, Seed: req.Seed, Format: format,
			System: req.System, User: req.User, Response: resp,
		}
		err = c.save()
		c.mu.Unlock()
		return resp, err
	default:
		return Response{}, fmt.Errorf("cassette: unknown mode %q", c.Mode)
	}
}

// Size reports the number of recorded entries.
func (c *Cassette) Size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}
