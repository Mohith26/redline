// cassette-gen generates a cassette file that contains a pre-recorded
// hypothesis response for a given target. The cassette entries are keyed on a
// SHA-256 of the exact Request the agents.Runner would send, so we build the
// same Request here and compute the key via llm.HashRequest (exposed only to
// this tool via internal access).
//
// Usage:
//
//	go run ./tools/cassette-gen -target bench/targets/retrystorm -out cassettes/retrystorm.json
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Mohith26/redline/internal/agents"
	"github.com/Mohith26/redline/internal/intake"
	"github.com/Mohith26/redline/internal/llm"
	"github.com/Mohith26/redline/internal/types"
)

func main() {
	target := flag.String("target", "", "target directory")
	out := flag.String("out", "", "output cassette path")
	model := flag.String("model", "qwen2.5:7b", "model name used to key cassette")
	flag.Parse()
	if *target == "" || *out == "" {
		fmt.Fprintln(os.Stderr, "usage: cassette-gen -target <dir> -out <file>")
		os.Exit(2)
	}
	if err := run(*target, *out, *model); err != nil {
		fmt.Fprintln(os.Stderr, "cassette-gen:", err)
		os.Exit(1)
	}
}

func run(targetDir, outPath, model string) error {
	// 1. Deterministic ServiceMap draft, same as the orchestrator uses at MAP.
	sm, err := intake.Draft(targetDir)
	if err != nil {
		return err
	}
	smBytes, _ := json.Marshal(sm)

	// 2. File excerpts for the suspect prompt. We hand-pick the retrystorm files.
	excerpts, err := readExcerpts(targetDir, []string{"src/edge/main.go", "src/api/main.go"})
	if err != nil {
		return err
	}

	// 3. Render the prompt exactly as the Runner would.
	prompts := agents.DefaultPrompts()
	p, ok := prompts.Get(agents.RoleSuspectRetryTimeout)
	if !ok {
		return fmt.Errorf("prompt for role %s missing", agents.RoleSuspectRetryTimeout)
	}
	promptText, _, err := p.Render(map[string]any{
		"ServiceMap":   string(smBytes),
		"FileExcerpts": excerpts,
	})
	if err != nil {
		return err
	}

	// 4. Build the Request shape the Runner constructs.
	req := llm.Request{
		Model:       model,
		System:      p.System,
		User:        promptText,
		Temperature: 0,
		Seed:        1,
		FormatJSON:  true,
	}
	key := hashKey(req)

	// 5. Build a schema-valid Hypothesis whose evidence lines match the real
	// source so the citation validator inside agents.Runner is happy.
	hyp := buildHypothesis(targetDir)
	hypBytes, err := json.Marshal(hyp)
	if err != nil {
		return err
	}

	// 6. Write the cassette.
	entry := map[string]any{
		"key":    key,
		"model":  model,
		"temp":   0.0,
		"seed":   1,
		"format": "json",
		"system": req.System,
		"user":   req.User,
		"response": map[string]any{
			"Text":    string(hypBytes),
			"Model":   model,
			"Tokens":  map[string]int{"prompt": 2000, "completion": 400, "total": 2400},
			"Usd":     0.0,
			"Elapsed": 10,
		},
	}
	all := []any{entry}
	b, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	return os.WriteFile(outPath, b, 0o644)
}

func readExcerpts(root string, rel []string) (string, error) {
	var sb strings.Builder
	for _, r := range rel {
		b, err := os.ReadFile(filepath.Join(root, r))
		if err != nil {
			return "", err
		}
		sb.WriteString("// " + r + "\n")
		sb.Write(b)
		sb.WriteString("\n")
	}
	return sb.String(), nil
}

// hashKey mirrors llm.hashRequest exactly. We cannot call it from outside the
// package, so we duplicate the shape. Keep this in sync with cassette.go.
func hashKey(r llm.Request) string {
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
	b, _ := json.Marshal(norm)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// buildHypothesis returns a Hypothesis for retrystorm whose evidence lines
// are read from the target source so citation validation passes.
func buildHypothesis(targetDir string) types.Hypothesis {
	ev := []types.EvidenceRef{}
	for _, f := range []string{"src/edge/main.go", "src/api/main.go"} {
		b, err := os.ReadFile(filepath.Join(targetDir, f))
		if err != nil {
			continue
		}
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "for i := 0; i < 3; i++") {
				ev = append(ev, types.EvidenceRef{File: f, Line: i + 1, Quote: "for i := 0; i < 3; i++"})
				break
			}
		}
	}
	return types.Hypothesis{
		ID:        "hyp_retry_timeout_1",
		Author:    "suspect.retry_timeout",
		Class:     "retry_timeout",
		Mechanism: "Both edge->api and api->store retry up to 3 times with no backoff. Under sustained load the downstream latency rises past the caller's timeout; each call fans out to 3 retries at two layers, so offered load to the store multiplies by up to 9x. The storm sustains after the generator returns to baseline because the two internal retry layers keep amplifying.",
		Evidence:  ev,
		Env: types.HypEnv{
			ClientRetry: &types.ClientRetry{Max: 3, Backoff: "none", TimeoutMS: 1000},
		},
		Trigger: types.Trigger{
			Load:      1.4,
			DurationS: 30,
		},
		PredictedVerdict: "METASTABLE_LOAD_RECOVERABLE",
		Signals:          []string{"retries_amplified", "cpu_saturated"},
		Falsifier:        "If removing the internal retry loops stops the collapse at the same trigger, the retry-amplification part is confirmed.",
		Prior:            0.75,
	}
}
