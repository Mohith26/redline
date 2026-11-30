package levers

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// dockerBin is the CLI path. Overridable in tests.
var dockerBin = "docker"

// cmdTimeout bounds every docker CLI invocation unless the context is tighter.
var cmdTimeout = 30 * time.Second

// runDocker runs the docker CLI with a bounded timeout. It mirrors the private
// helper inside internal/sandbox; duplicating 10 lines is simpler than adding
// an exported helper.
func runDocker(ctx context.Context, args ...string) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, cmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, dockerBin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return stdout.String(), ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return stdout.String(), fmt.Errorf("docker %s: %s", strings.Join(args, " "), msg)
	}
	return stdout.String(), nil
}
