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
	"regexp"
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
	// RepairCitations relocates a citation whose quote is a real line of the
	// cited file but whose line number is wrong (small models miscount): if
	// the quote (at least 12 characters) matches exactly one line of that
	// file, the line number is corrected. Repairs are counted in
	// LastRepaired; the exact-citation outcome is in LastExact.
	RepairCitations bool
	LastRepaired    int
	LastExact       bool
	// LastRedactions counts secret-looking values redacted from the last prompt.
	LastRedactions int
	// Files lists the source files the agent was shown; repair may move a
	// citation whose file does not exist to the one shown file holding the
	// quote.
	Files []string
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
	// Constraint 5: refuse only a high-confidence credential; redact the
	// values of secret-looking assignments and keep the identifiers.
	if llm.HasHighConfidenceSecret(prompt) {
		return nil, errors.New("agents: refusing to send prompt containing a credential-shaped string")
	}
	prompt, r.LastRedactions = llm.RedactValues(prompt)
	if r.Budget != nil {
		if err := r.Budget.Reserve(2000, 0); err != nil {
			return nil, err
		}
	}
	// Pass the output schema to the provider so Ollama's structured output can
	// constrain tokens to a valid JSON object. Providers that don't honor
	// JSONSchema (frontier / cassette) ignore it.
	schemaRaw, _ := schemas.Raw(schemaKind)
	if schemaKind == schemas.KindHypothesis {
		if ord := evidenceFirstSchema(schemaRaw); ord != nil {
			schemaRaw = ord
		}
	}
	// MaxTokens bounds a runaway structured generation (a local model can
	// loop inside a JSON string until the context fills); a hypothesis is
	// 300-700 tokens.
	req := llm.Request{Model: model, System: tmpl.System, User: prompt, Temperature: 0, Seed: 1, FormatJSON: true, JSONSchema: schemaRaw, MaxTokens: 1200}
	resp, err := r.Provider.Generate(ctx, req)
	if err != nil {
		return nil, err
	}
	if r.Budget != nil {
		r.Budget.Commit(resp.Tokens.Total, resp.Usd)
	}
	raw := []byte(strings.TrimSpace(resp.Text))

	if schemaKind == schemas.KindHypothesis {
		raw, _ = normalizePrior(raw)
	}
	// Validate against the role's output schema.
	validator, err := schemas.Get()
	if err != nil {
		return raw, fmt.Errorf("agents: schema validator: %w", err)
	}
	if err := validator.ValidateJSON(schemaKind, raw); err != nil {
		return raw, fmt.Errorf("agents: output failed %s schema: %w", schemaKind, err)
	}

	// Citation validation for Hypothesis outputs.
	r.LastRepaired, r.LastExact = 0, false
	if schemaKind == schemas.KindHypothesis && r.FileReader != nil {
		raw = stripLinePrefixes(raw)
		err := validateCitations(ctx, raw, r.FileReader)
		r.LastExact = err == nil
		if err != nil && r.RepairCitations {
			if fixed, n := repairCitations(ctx, raw, r.FileReader, r.Files...); n > 0 {
				if err2 := validateCitations(ctx, fixed, r.FileReader); err2 == nil {
					r.LastRepaired = n
					return fixed, nil
				}
			}
		}
		if err != nil {
			return raw, fmt.Errorf("agents: citation check: %w", err)
		}
	}
	return raw, nil
}

var linePrefixRE = regexp.MustCompile(`(?m)^\s*\d+\|\s?`)

// stripLinePrefixes removes the "  45| " numbering a model copied from the
// numbered excerpts into a quote.
func stripLinePrefixes(raw []byte) []byte {
	var h map[string]any
	if json.Unmarshal(raw, &h) != nil {
		return raw
	}
	ev, ok := h["evidence"].([]any)
	if !ok {
		return raw
	}
	changed := false
	for _, e := range ev {
		m, ok := e.(map[string]any)
		if !ok {
			continue
		}
		if q, ok := m["quote"].(string); ok {
			if nq := linePrefixRE.ReplaceAllString(q, ""); nq != q {
				m["quote"], changed = nq, true
			}
		}
	}
	if !changed {
		return raw
	}
	b, err := json.Marshal(h)
	if err != nil {
		return raw
	}
	return b
}

// repairCitations corrects line numbers of quotes that match exactly one
// line of the cited file (first non-blank quoted line, >= 12 characters).
func repairCitations(ctx context.Context, raw []byte, read func(ctx context.Context, file string, line int) (string, error), shown ...string) ([]byte, int) {
	var h map[string]any
	if json.Unmarshal(raw, &h) != nil {
		return raw, 0
	}
	ev, _ := h["evidence"].([]any)
	n := 0
	for _, e := range ev {
		m, ok := e.(map[string]any)
		if !ok {
			continue
		}
		file, _ := m["file"].(string)
		q, _ := m["quote"].(string)
		line, _ := m["line"].(float64)
		if file == "" {
			continue
		}
		one, _ := json.Marshal(map[string]any{"evidence": []any{m}})
		if validateCitations(ctx, one, read) == nil {
			continue
		}
		first := ""
		for _, l := range strings.Split(q, "\n") {
			if strings.TrimSpace(l) != "" {
				first = strings.TrimSpace(l)
				break
			}
		}
		if len(first) < 12 {
			continue
		}
		// The cited file first; if it does not exist, every shown file.
		files := []string{file}
		exists := false
		for i := 1; i <= 50 && !exists; i++ {
			_, err := read(ctx, file, i)
			exists = err == nil
		}
		if !exists {
			files = shown
		}
		hitFile, hit, hits := "", 0, 0
		for _, f := range files {
			misses := 0
			for i := 1; i <= 5000 && misses < 50; i++ {
				t, err := read(ctx, f, i)
				if err != nil {
					misses++
					continue
				}
				misses = 0
				if strings.TrimSpace(t) != "" && containsFold(t, first) {
					hitFile, hit, hits = f, i, hits+1
				}
			}
		}
		if hits == 1 && (float64(hit) != line || hitFile != file) {
			m["line"], m["file"] = hit, hitFile
			n++
		}
	}
	if n == 0 {
		return raw, 0
	}
	b, err := json.Marshal(h)
	if err != nil {
		return raw, 0
	}
	return b, n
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
		if e.Line < 1 || e.File == "" || strings.TrimSpace(e.Quote) == "" {
			return fmt.Errorf("citation malformed: %+v", e)
		}
		// A multi-line quote is checked line by line: every non-blank quoted
		// line must be a real line within 3 lines of the cited span.
		var qlines []string
		for _, q := range strings.Split(e.Quote, "\n") {
			if strings.TrimSpace(q) != "" {
				qlines = append(qlines, strings.TrimSpace(q))
			}
		}
		if len(qlines) == 1 && strings.Contains(qlines[0], "...") && elidedSpanMatches(ctx, read, e.File, e.Line, qlines[0]) {
			continue
		}
		if len(qlines) == 1 && joinedSpanMatches(ctx, read, e.File, e.Line, qlines[0]) {
			continue
		}
		for _, q := range qlines {
			found := false
			for line := e.Line - 3; line <= e.Line+3+len(qlines) && !found; line++ {
				if line < 1 {
					continue
				}
				text, err := read(ctx, e.File, line)
				if err != nil {
					continue
				}
				found = quoteMatches(text, q)
			}
			if !found {
				return fmt.Errorf("quote %q not found near %s:%d", q, e.File, e.Line)
			}
		}
	}
	return nil
}

func containsFold(hay, needle string) bool {
	return strings.Contains(strings.ToLower(hay), strings.ToLower(needle))
}

// quoteMatches reports whether quoted text q is on source line text. A blank
// (or near-blank) line matches nothing. An abbreviated quote ("a(...)")
// matches when every elided segment of at least 4 characters is on the line,
// in order.
func quoteMatches(text, q string) bool {
	t := strings.TrimSpace(text)
	if len(t) < 4 {
		return false
	}
	// The quote may carry a little extra around the line (whitespace, a
	// trailing comment), but not a whole invented remainder.
	if containsFold(t, q) || (containsFold(q, t) && len(t)*5 >= len(q)*4) {
		return true
	}
	if !strings.Contains(q, "...") && !strings.Contains(q, "\u2026") {
		return false
	}
	lt := strings.ToLower(t)
	pos, segs := 0, 0
	for _, seg := range strings.FieldsFunc(q, func(r rune) bool { return r == '.' || r == '\u2026' }) {
		seg = strings.ToLower(strings.TrimSpace(seg))
		if len(seg) < 4 {
			continue
		}
		k := strings.Index(lt[pos:], seg)
		if k < 0 {
			return false
		}
		pos += k + len(seg)
		segs++
	}
	return segs > 0
}

// hypothesisFieldOrder is the generation order given to constrained decoding:
// the model cites code and explains the mechanism BEFORE it names the class
// (evidence-first), so the class follows from what it read rather than from
// a prior over class names. Validation still uses the schema file as is.
var hypothesisFieldOrder = []string{"id", "author", "evidence", "mechanism", "class", "env", "trigger", "predicted_verdict", "signals", "falsifier", "prior"}

// evidenceFirstSchema re-emits the Hypothesis schema with its properties (and
// required list) in hypothesisFieldOrder. Go maps marshal in sorted key order,
// which would put "class" before "evidence".
func evidenceFirstSchema(raw any) json.RawMessage {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	props, ok := m["properties"].(map[string]any)
	if !ok {
		return nil
	}
	var b strings.Builder
	b.WriteString(`{"type":"object","required":[`)
	for i, k := range hypothesisFieldOrder {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "%q", k)
	}
	b.WriteString(`],"properties":{`)
	for i, k := range hypothesisFieldOrder {
		v, ok := props[k]
		if !ok {
			return nil
		}
		vb, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "%q:%s", k, vb)
	}
	b.WriteString(`}}`)
	return json.RawMessage(b.String())
}

// elidedSpanMatches accepts a one-line abbreviated quote of a short code
// span ("func f(...) { ... client.Post(...) ... }"): every elided segment of
// at least 4 characters must appear, in order, on the real lines from 3 lines
// before the cited line to 30 lines after it.
func elidedSpanMatches(ctx context.Context, read func(ctx context.Context, file string, line int) (string, error), file string, line int, q string) bool {
	var segs []string
	for _, seg := range strings.Split(q, "...") {
		seg = strings.TrimSpace(seg)
		seg = strings.Trim(seg, "(){};, ")
		if len(seg) >= 4 {
			segs = append(segs, strings.ToLower(seg))
		}
	}
	if len(segs) < 2 {
		return false
	}
	k := 0
	for l := line - 3; l <= line+30 && k < len(segs); l++ {
		if l < 1 {
			continue
		}
		t, err := read(ctx, file, l)
		if err != nil {
			continue
		}
		lt := strings.ToLower(t)
		for k < len(segs) && strings.Contains(lt, segs[k]) {
			k++
		}
	}
	return k == len(segs)
}

// normalizePrior rescales a prior written as a percentage or on a 0-10 scale
// (local models do this) into [0,1] before schema validation; the count of
// rescaled values is returned.
func normalizePrior(raw []byte) ([]byte, int) {
	var h map[string]any
	if json.Unmarshal(raw, &h) != nil {
		return raw, 0
	}
	p, ok := h["prior"].(float64)
	if !ok || p <= 1 {
		return raw, 0
	}
	switch {
	case p <= 10:
		h["prior"] = p / 10
	case p <= 100:
		h["prior"] = p / 100
	default:
		return raw, 0
	}
	b, err := json.Marshal(h)
	if err != nil {
		return raw, 0
	}
	return b, 1
}

var wsRE = regexp.MustCompile(`\s+`)
var punctWS = regexp.MustCompile(`\s*([{}()\[\],;:=])\s*`)

// normCode collapses whitespace (and the whitespace around punctuation) so a
// multi-line statement quoted on one line compares equal to the source.
func normCode(s string) string {
	// A statement separator written as ";" on one line is a newline in the
	// source; a trailing comma before a closing bracket is layout only.
	s = strings.ReplaceAll(s, ";", " ")
	s = wsRE.ReplaceAllString(strings.TrimSpace(s), " ")
	s = punctWS.ReplaceAllString(s, "$1")
	s = trailingComma.ReplaceAllString(s, "$1")
	return strings.ToLower(s)
}

var trailingComma = regexp.MustCompile(`,([}\])])`)

// joinedSpanMatches accepts a one-line quote (at least 20 characters) of a
// multi-line statement: the quote, whitespace-normalized, must be a substring
// of the whitespace-normalized source from 3 lines before the cited line to
// 30 lines after it.
func joinedSpanMatches(ctx context.Context, read func(ctx context.Context, file string, line int) (string, error), file string, line int, q string) bool {
	nq := normCode(stripCommentMarker(q))
	if len(nq) < 20 {
		return false
	}
	var b strings.Builder
	for l := line - 3; l <= line+30; l++ {
		if l < 1 {
			continue
		}
		t, err := read(ctx, file, l)
		if err != nil {
			continue
		}
		b.WriteString(stripCommentMarker(t))
		b.WriteString(" ")
	}
	return strings.Contains(normCode(b.String()), normCode(stripCommentMarker(q)))
}

// stripCommentMarker removes a leading line-comment marker, so a comment that
// wraps over several lines can be quoted as one sentence.
func stripCommentMarker(s string) string {
	t := strings.TrimSpace(s)
	for _, m := range []string{"//", "#", "*", "/*"} {
		if strings.HasPrefix(t, m) {
			return strings.TrimSpace(strings.TrimPrefix(t, m))
		}
	}
	return s
}
