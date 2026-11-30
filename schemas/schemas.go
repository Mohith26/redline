// Package schemas embeds the Redline JSON Schemas and provides a validator.
// Schema files live next to this file as <kind>.schema.json so they are both
// human-readable reference docs and Go-embedded data.
package schemas

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

//go:embed *.schema.json
var files embed.FS

// Kind names the Redline artifact being validated.
type Kind string

const (
	KindInvestigation Kind = "investigation"
	KindServiceMap    Kind = "servicemap"
	KindHypothesis    Kind = "hypothesis"
	KindExperiment    Kind = "experiment"
	KindRun           Kind = "run"
	KindVerdict       Kind = "verdict"
	KindFinding       Kind = "finding"
	KindFix           Kind = "fix"
	KindReplay        Kind = "replay"
)

var (
	once     sync.Once
	compiled map[Kind]*jsonschema.Schema
	compErr  error
)

// Validator holds the compiled schemas (initialised lazily).
type Validator struct{}

// Get returns the singleton validator or the compilation error.
func Get() (*Validator, error) {
	once.Do(func() {
		compiled, compErr = loadAll()
	})
	if compErr != nil {
		return nil, compErr
	}
	return &Validator{}, nil
}

func loadAll() (map[Kind]*jsonschema.Schema, error) {
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	known := map[string]Kind{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".schema.json") {
			continue
		}
		data, err := files.ReadFile(name)
		if err != nil {
			return nil, err
		}
		var doc any
		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		if err := c.AddResource(name, doc); err != nil {
			return nil, fmt.Errorf("add %s: %w", name, err)
		}
		base := strings.TrimSuffix(name, ".schema.json")
		known[name] = Kind(base)
	}
	out := map[Kind]*jsonschema.Schema{}
	for name, kind := range known {
		s, err := c.Compile(name)
		if err != nil {
			return nil, fmt.Errorf("compile %s: %w", name, err)
		}
		out[kind] = s
	}
	return out, nil
}

// Validate checks a decoded JSON value against the kind's schema.
func (v *Validator) Validate(kind Kind, doc any) error {
	s, ok := compiled[kind]
	if !ok {
		return fmt.Errorf("unknown kind %q", kind)
	}
	return s.Validate(doc)
}

// ValidateJSON unmarshals raw JSON then validates.
func (v *Validator) ValidateJSON(kind Kind, raw []byte) error {
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	return v.Validate(kind, doc)
}

// Raw returns the parsed JSON Schema for the kind as a generic map, suitable
// for passing to Ollama's `format: <schema>` parameter.
func Raw(kind Kind) (any, error) {
	name := string(kind) + ".schema.json"
	data, err := files.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var doc any
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// Kinds returns all known kinds in alphabetical order.
func Kinds() []Kind {
	out := make([]Kind, 0, len(compiled))
	for k := range compiled {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
