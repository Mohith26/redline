package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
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
		// A local model may have to wait for Ollama to load it (or for another
		// model's runner to go idle) before the first token, so the default
		// timeout is generous; REDLINE_LLM_TIMEOUT_S overrides it.
		to := 900 * time.Second
		if v, err := strconv.Atoi(os.Getenv("REDLINE_LLM_TIMEOUT_S")); err == nil && v > 0 {
			to = time.Duration(v) * time.Second
		}
		client = &http.Client{Timeout: to}
	}
	body := ollamaGenReq{
		Model: model, Prompt: req.User, System: req.System, Stream: false,
		Options: map[string]any{"temperature": req.Temperature},
	}
	if n := NumCtx(); n != DefaultOllamaCtx {
		body.Options["num_ctx"] = n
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

// DefaultOllamaCtx is Ollama's default context window.
const DefaultOllamaCtx = 4096

// NumCtx is the context window used for Ollama requests. The default is
// Ollama's own (4096) and is NOT sent as an option: a different num_ctx makes
// Ollama reload a model that another process may be using with the default.
// REDLINE_LLM_NUM_CTX raises it (then prompts may carry more source).
func NumCtx() int {
	if v, err := strconv.Atoi(os.Getenv("REDLINE_LLM_NUM_CTX")); err == nil && v >= 2048 {
		return v
	}
	return DefaultOllamaCtx
}
