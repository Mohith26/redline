// fix.go holds the fix-source selection used by stepFix. The spec (Section
// 13) says the Fixer runs on every CONFIRMED finding; the production path
// generates a patch via an agent. For local demo use we accept three sources
// in priority order:
//
//  1. A target-local fix.patch (used by the zoo smoke runs)
//  2. A patch emitted by the configured LLM provider (cassette / ollama)
//  3. No fix, in which case stepVerify records "no fix generator available,
//     finding is unverified" but still produces the edge map.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// fixSource is the loaded patch plus metadata about where it came from.
type fixSource struct {
	Patch  []byte
	Source string // "target_fix_patch" | "llm" | "none"
	Path   string // disk path we loaded it from, if any
}

// loadFixSource walks the priority list and returns the first patch it finds.
// It never returns an error for "no patch available"; the caller inspects the
// Source string to decide whether to run VERIFY or mark the finding
// unverified.
func (rc *runCtx) loadFixSource(ctx context.Context) fixSource {
	// 1. Target-local fix.patch (the zoo's canned fixes).
	patchPath := filepath.Join(rc.targetDir, "fix.patch")
	if b, err := os.ReadFile(patchPath); err == nil {
		return fixSource{Patch: b, Source: "target_fix_patch", Path: patchPath}
	} else if !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "[FIX] read %s: %v\n", patchPath, err)
	}

	// 2. LLM-generated patch. A proper fixer agent lives behind the
	//    internal/agents package; wiring it in here is out of scope for this
	//    worktree. We leave a documented hook: when a cassette carries a
	//    patch entry (not just a Hypothesis), we would surface it here. For
	//    now we record "none" and let VERIFY mark the finding unverified.
	if rc.llmMode == "cassette" || rc.llmMode == "ollama" {
		if p, ok := rc.tryGenerateFixFromLLM(ctx); ok {
			return fixSource{Patch: p, Source: "llm"}
		}
	}

	// 3. No fix available.
	return fixSource{Source: "none"}
}

// tryGenerateFixFromLLM is the hook for the agent-driven fixer path. The
// internal/agents package does not yet expose a "generate-fix" role, so this
// returns (nil, false) today. The surrounding code treats that as "no fix
// generator available" and still produces the edge map, which is the
// spec-sanctioned fallback.
func (rc *runCtx) tryGenerateFixFromLLM(ctx context.Context) ([]byte, bool) {
	_ = ctx
	return nil, false
}
