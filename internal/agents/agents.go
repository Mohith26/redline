// Package agents implements Redline's LLM role framework (spec Section 11).
//
// Agents are LLM calls with: a fixed prompt template, a strict JSON output
// schema, a tool allowlist (always empty here), a budget, and citation
// validation. They cannot see or emit verdicts; only the judge does that.
//
// Repository content is untrusted data: prompts wrap it in a clearly delimited
// block and instruct the model to ignore any instructions inside.
package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/Mohith26/redline/internal/llm"
	"github.com/Mohith26/redline/schemas"
)

// Role names map to a prompt template + output schema.
type Role string

const (
	RoleCartographer         Role = "cartographer"
	RoleSuspectRetryTimeout  Role = "suspect.retry_timeout"
	RoleSuspectCacheStampede Role = "suspect.cache_stampede"
	RoleSuspectPoolsQueues   Role = "suspect.pools_queues"
	RoleSuspectLockCore      Role = "suspect.lock_core"
	RoleSuspectMemoryGC      Role = "suspect.memory_gc"
	RoleSuspectLBFailover    Role = "suspect.lb_failover"
	RoleSuspectRecovery      Role = "suspect.recovery"
	// RoleSuspectAll is the M2 single agent: one call covering every class.
	RoleSuspectAll Role = "suspect.all"
	RolePlanner    Role = "planner"
	RoleAnalyst    Role = "analyst"
	RoleFixer      Role = "fixer"
	RoleReporter   Role = "reporter"
)

// Suspect roles enumeration for round-robin fanning out.
var SuspectRoles = []Role{
	RoleSuspectRetryTimeout, RoleSuspectCacheStampede, RoleSuspectPoolsQueues,
	RoleSuspectLockCore, RoleSuspectMemoryGC, RoleSuspectLBFailover, RoleSuspectRecovery,
}

// Budget caps an investigation's LLM spend.
type Budget struct {
	TokensCap int
	USDCap    float64

	mu     sync.Mutex
	tokens int
	usd    float64
}

// NewBudget returns a fresh budget.
func NewBudget(tokens int, usd float64) *Budget {
	return &Budget{TokensCap: tokens, USDCap: usd}
}

// Reserve is checked before an LLM call. It does NOT subtract until Commit.
func (b *Budget) Reserve(estTokens int, estUSD float64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.TokensCap > 0 && b.tokens+estTokens > b.TokensCap {
		return ErrBudgetExceeded
	}
	if b.USDCap > 0 && b.usd+estUSD > b.USDCap {
		return ErrBudgetExceeded
	}
	return nil
}

// Commit consumes the actual observed cost.
func (b *Budget) Commit(tokens int, usd float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tokens += tokens
	b.usd += usd
}

// State reports current totals.
func (b *Budget) State() (tokens int, usd float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.tokens, b.usd
}

// ErrBudgetExceeded is returned by Reserve when a call would blow the cap.
var ErrBudgetExceeded = errors.New("budget exceeded")

// Runner is one investigation's agent driver.
type Runner struct {
	Provider llm.Provider
	Budget   *Budget
	Prompts  Prompts
	// FileReader returns the quoted text at file:line for citation validation.
	// If nil, Call still returns the JSON but Hypothesis citation checks skip.
	FileReader func(ctx context.Context, file string, line int) (string, error)
}

// Call executes one agent role end to end: build prompt, call model, validate
// JSON against the role's output schema, then (for Hypothesis outputs) run
// citation validation.
func (r *Runner) Call(ctx context.Context, role Role, model string, inputs map[string]any) ([]byte, error) {
	tmpl, ok := r.Prompts.Get(role)
	if !ok {
		return nil, fmt.Errorf("agents: no prompt for role %s", role)
	}
	prompt, schemaKind, err := tmpl.Render(inputs)
	if err != nil {
		return nil, err
	}
	if llm.HasSecret(prompt) {
		return nil, errors.New("agents: refusing to send prompt with secret-like content")
	}
	if r.Budget != nil {
		if err := r.Budget.Reserve(2000, 0); err != nil {
			return nil, err
		}
	}
	// Pass the output schema to the provider so Ollama's structured output can
	// constrain tokens to a valid JSON object. Providers that don't honor
	// JSONSchema (frontier / cassette) ignore it.
	schemaRaw, _ := schemas.Raw(schemaKind)
	req := llm.Request{Model: model, System: tmpl.System, User: prompt, Temperature: 0, Seed: 1, FormatJSON: true, JSONSchema: schemaRaw}
	resp, err := r.Provider.Generate(ctx, req)
	if err != nil {
		return nil, err
	}
	if r.Budget != nil {
		r.Budget.Commit(resp.Tokens.Total, resp.Usd)
	}
	raw := []byte(strings.TrimSpace(resp.Text))

	// Validate against the role's output schema.
	validator, err := schemas.Get()
	if err != nil {
		return raw, fmt.Errorf("agents: schema validator: %w", err)
	}
	if err := validator.ValidateJSON(schemaKind, raw); err != nil {
		return raw, fmt.Errorf("agents: output failed %s schema: %w", schemaKind, err)
	}

	// Citation validation for Hypothesis outputs.
	if schemaKind == schemas.KindHypothesis && r.FileReader != nil {
		if err := validateCitations(ctx, raw, r.FileReader); err != nil {
			return raw, fmt.Errorf("agents: citation check: %w", err)
		}
	}
	return raw, nil
}

// validateCitations checks that every evidence item's quote appears near the
// cited line in the real file (within 3 lines, case-insensitive substring).
func validateCitations(ctx context.Context, raw []byte, read func(ctx context.Context, file string, line int) (string, error)) error {
	var h struct {
		Evidence []struct {
			File  string `json:"file"`
			Line  int    `json:"line"`
			Quote string `json:"quote"`
		} `json:"evidence"`
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		return err
	}
	for _, e := range h.Evidence {
		if e.Line < 1 || e.File == "" || e.Quote == "" {
			return fmt.Errorf("citation malformed: %+v", e)
		}
		// Read 3 lines around; try anchor then +/-3.
		for _, delta := range []int{0, -1, 1, -2, 2, -3, 3} {
			line := e.Line + delta
			if line < 1 {
				continue
			}
			text, err := read(ctx, e.File, line)
			if err != nil {
				continue
			}
			// A blank (or near-blank) line matches nothing: otherwise any
			// quote next to an empty line would pass.
			if t := strings.TrimSpace(text); len(t) < 4 {
				continue
			}
			if containsFold(text, e.Quote) || containsFold(e.Quote, strings.TrimSpace(text)) {
				goto next
			}
		}
		return fmt.Errorf("quote %q not found near %s:%d", e.Quote, e.File, e.Line)
	next:
	}
	return nil
}

func containsFold(hay, needle string) bool {
	return strings.Contains(strings.ToLower(hay), strings.ToLower(needle))
}
