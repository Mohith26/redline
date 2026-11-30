package llm

import (
	"context"
	"errors"
)

// Paid providers are implemented as stubs that refuse to call out unless
// AllowPaid is explicitly set AND an API key is present AND the caller passed
// an explicit dollar cap. Section 3 constraint 1 keeps them off by default.

// AnthropicProvider stub.
type AnthropicProvider struct {
	BaseURL string
	Model   string
	APIKey  string
}

// Name identifies the provider.
func (a *AnthropicProvider) Name() string { return "anthropic" }

// Generate refuses: Section 3 constraint 1 blocks paid providers without an
// approved dollar cap and a key supplied at runtime by the user.
func (a *AnthropicProvider) Generate(ctx context.Context, req Request) (Response, error) {
	if a.APIKey == "" {
		return Response{}, errors.New("anthropic: API key required (runtime env only; Section 3)")
	}
	// A real implementation would call the Messages API here. Until Mohith
	// enables paid providers with an explicit cap (Study S3), we refuse.
	return Response{}, errors.New("anthropic: refusing to spend; study S3 is gated on Mohith's cap")
}

func defaultAnthropicURL(u string) string {
	if u == "" {
		return "https://api.anthropic.com"
	}
	return u
}

// OpenAIProvider stub.
type OpenAIProvider struct {
	BaseURL string
	Model   string
	APIKey  string
}

// Name identifies the provider.
func (o *OpenAIProvider) Name() string { return "openai" }

// Generate refuses, see AnthropicProvider.Generate.
func (o *OpenAIProvider) Generate(ctx context.Context, req Request) (Response, error) {
	if o.APIKey == "" {
		return Response{}, errors.New("openai: API key required (runtime env only; Section 3)")
	}
	return Response{}, errors.New("openai: refusing to spend; study S3 is gated on Mohith's cap")
}

func defaultOpenAIURL(u string) string {
	if u == "" {
		return "https://api.openai.com"
	}
	return u
}
