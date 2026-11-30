//go:build wildprobe

// agent_inputs_probe_test.go reports, for each wild target, the source files
// the engine's code-reading agents would be shown (the first five files with
// knob evidence in the deterministic ServiceMap, as in cmd/redline) and
// whether each trips the prompt secret guard (internal/llm.HasSecret), which
// makes the agents refuse the whole prompt.
//
//	go test -tags=wildprobe -run TestAgentInputs -v ./bench/wild/
package wild

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mohith26/redline/internal/intake"
	"github.com/Mohith26/redline/internal/llm"
)

func TestAgentInputs(t *testing.T) {
	for _, n := range []string{"openfga", "dex", "postgrest", "memos", "hasura"} {
		dir := filepath.Join(".", n)
		sm, err := intake.Draft(dir)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		var files []string
		for _, s := range sm.Services {
			for _, k := range s.Knobs {
				i := strings.LastIndex(k.Evidence, ":")
				if i < 0 {
					continue
				}
				f := k.Evidence[:i]
				if !seen[f] && len(files) < 5 {
					seen[f] = true
					files = append(files, f)
				}
			}
		}
		fmt.Printf("== %s knob-files=%d\n", n, len(files))
		for _, f := range files {
			b, _ := os.ReadFile(filepath.Join(dir, f))
			fmt.Printf("   %-70s bytes=%-7d secret_guard=%v\n", f, len(b), llm.HasSecret(string(b)))
		}
	}
}
