package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// OllamaProvider calls a local Ollama server (default http://localhost:11434).
type OllamaProvider struct {
	BaseURL string
	Model   string
	Client  *http.Client
}

func defaultOllamaURL(u string) string {
	if u == "" {
		return "http://localhost:11434"
	}
	return u
}

// Name identifies the provider.
func (o *OllamaProvider) Name() string { return "ollama" }

type ollamaGenReq struct {
	Model   string         `json:"model"`
	Prompt  string         `json:"prompt"`
	System  string         `json:"system,omitempty"`
	Stream  bool           `json:"stream"`
	Format  any            `json:"format,omitempty"`
	Options map[string]any `json:"options,omitempty"`
}

type ollamaGenResp struct {
	Model              string `json:"model"`
	Response           string `json:"response"`
	Done               bool   `json:"done"`
	PromptEvalCount    int    `json:"prompt_eval_count"`
	EvalCount          int    `json:"eval_count"`
	TotalDuration      int64  `json:"total_duration"`
	PromptEvalDuration int64  `json:"prompt_eval_duration"`
}

// Generate implements Provider by calling /api/generate.
func (o *OllamaProvider) Generate(ctx context.Context, req Request) (Response, error) {
	if o.Model == "" && req.Model == "" {
		return Response{}, errors.New("ollama: model required")
	}
	model := req.Model
	if model == "" {
		model = o.Model
	}
	client := o.Client
	if client == nil {
		client = &http.Client{Timeout: 120 * time.Second}
	}
	body := ollamaGenReq{
		Model: model, Prompt: req.User, System: req.System, Stream: false,
		Options: map[string]any{"temperature": req.Temperature},
	}
	if req.Seed != 0 {
		body.Options["seed"] = req.Seed
	}
	if req.MaxTokens > 0 {
		body.Options["num_predict"] = req.MaxTokens
	}
	if req.FormatJSON {
		if req.JSONSchema != nil {
			body.Format = req.JSONSchema
		} else {
			body.Format = "json"
		}
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return Response{}, err
	}
	url := o.BaseURL + "/api/generate"
	start := time.Now()
	httpReq, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(buf))
	if err != nil {
		return Response{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(resp.Body)
		return Response{}, fmt.Errorf("ollama %d: %s", resp.StatusCode, string(b))
	}
	var r ollamaGenResp
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return Response{}, err
	}
	return Response{
		Text:    r.Response,
		Model:   r.Model,
		Tokens:  Tokens{Prompt: r.PromptEvalCount, Completion: r.EvalCount, Total: r.PromptEvalCount + r.EvalCount},
		Usd:     0,
		Elapsed: time.Since(start).Milliseconds(),
	}, nil
}
