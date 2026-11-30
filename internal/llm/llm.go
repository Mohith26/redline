// Package llm is Redline's provider-agnostic LLM interface.
//
// Three providers (Section 5, 11.3):
//
//   ollama    - local, default; models already pulled (qwen2.5:7b, llama3.1:8b).
//   anthropic - disabled at runtime until Mohith sets a key AND a dollar cap.
//   openai    - disabled at runtime until Mohith sets a key AND a dollar cap.
//   cassette  - replay-only provider for deterministic tests and CI.
//
// All provider calls flow through Record/Replay cassettes keyed by
// (prompt hash, model, params). Tests use the cassette provider; CI uses it
// too, so no network call escapes a test unless explicitly whitelisted.
package llm

import (
	"context"
	"errors"
	"fmt"
)

// ErrDisabled means the provider is intentionally off (no approved cap).
var ErrDisabled = errors.New("provider disabled (no approved spend cap)")

// ErrNoCassette means the cassette provider does not have a recorded response.
var ErrNoCassette = errors.New("no cassette entry for prompt")

// Request is a single LLM call.
type Request struct {
	Model       string
	System      string // system prompt (may be empty)
	User        string // user prompt
	Temperature float64
	Seed        int
	// FormatJSON requests JSON mode. If JSONSchema is set, pass it to the provider
	// (Ollama supports `format: schema`; frontier providers vary).
	FormatJSON bool
	JSONSchema any
	// MaxTokens caps output; 0 means provider default.
	MaxTokens int
}

// Response wraps the generated text and accounting info.
type Response struct {
	Text    string
	Model   string
	Tokens  Tokens
	Usd     float64 // 0 for local
	Elapsed int64   // milliseconds
}

// Tokens is the (prompt, completion, total) triple.
type Tokens struct {
	Prompt     int `json:"prompt"`
	Completion int `json:"completion"`
	Total      int `json:"total"`
}

// Provider is the one call surface used by agents.
type Provider interface {
	Name() string
	Generate(ctx context.Context, req Request) (Response, error)
}

// Config picks and configures a provider.
type Config struct {
	Provider string // ollama | cassette | anthropic | openai
	Model    string
	BaseURL  string // for ollama/anthropic/openai overrides
	APIKey   string // only used if the paid providers are allowed
	// CassettePath used by provider=cassette or wrapped providers in record/replay.
	CassettePath string
	// CassetteMode: "replay" (default), "record" (only when explicitly enabled), "off".
	CassetteMode string
	// AllowPaid must be true for anthropic/openai; defaults to false.
	AllowPaid bool
}

// New constructs a provider per config. It wraps the chosen provider in a
// Cassette if CassetteMode != "off".
func New(cfg Config) (Provider, error) {
	var base Provider
	switch cfg.Provider {
	case "", "ollama":
		base = &OllamaProvider{BaseURL: defaultOllamaURL(cfg.BaseURL), Model: cfg.Model}
	case "cassette":
		if cfg.CassettePath == "" {
			return nil, errors.New("cassette provider requires CassettePath")
		}
		return NewCassetteOnly(cfg.CassettePath)
	case "anthropic":
		if !cfg.AllowPaid || cfg.APIKey == "" {
			return nil, fmt.Errorf("anthropic: %w", ErrDisabled)
		}
		base = &AnthropicProvider{BaseURL: defaultAnthropicURL(cfg.BaseURL), Model: cfg.Model, APIKey: cfg.APIKey}
	case "openai":
		if !cfg.AllowPaid || cfg.APIKey == "" {
			return nil, fmt.Errorf("openai: %w", ErrDisabled)
		}
		base = &OpenAIProvider{BaseURL: defaultOpenAIURL(cfg.BaseURL), Model: cfg.Model, APIKey: cfg.APIKey}
	default:
		return nil, fmt.Errorf("unknown provider %q", cfg.Provider)
	}
	if cfg.CassettePath != "" && cfg.CassetteMode != "off" {
		mode := cfg.CassetteMode
		if mode == "" {
			mode = "replay"
		}
		return WrapCassette(base, cfg.CassettePath, mode)
	}
	return base, nil
}
