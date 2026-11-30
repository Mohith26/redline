package sandbox

import (
	"bufio"
	"context"
	"fmt"
	"strings"
)

// Reap removes every container, network, and (not used here, but defended
// against) volume with the given investigation label. It never calls an
// unscoped prune. If invID is empty it refuses to do anything.
//
// Returns a summary of what was removed.
type ReapSummary struct {
	Containers []string
	Networks   []string
}

// Reap scopes every deletion with --filter label=redline.investigation=<id>.
// Safe to call multiple times; already-gone resources are not an error.
func Reap(ctx context.Context, invID string) (ReapSummary, error) {
	var sum ReapSummary
	if strings.TrimSpace(invID) == "" {
		return sum, fmt.Errorf("reap: investigation id required")
	}
	label := fmt.Sprintf("%s=%s", LabelInvestigation, invID)

	// Containers first (they can hold the network).
	ids, err := labeledIDs(ctx, "container", label)
	if err != nil {
		return sum, err
	}
	if len(ids) > 0 {
		args := append([]string{"rm", "-f"}, ids...)
		if _, err := runDocker(ctx, 0, args...); err != nil {
			// A container may have disappeared between ps and rm; log and continue.
			if !strings.Contains(err.Error(), "No such container") {
				return sum, fmt.Errorf("reap containers: %w", err)
			}
		}
		sum.Containers = ids
	}

	// Networks.
	nets, err := labeledIDs(ctx, "network", label)
	if err != nil {
		return sum, err
	}
	for _, id := range nets {
		if _, err := runDocker(ctx, 0, "network", "rm", id); err != nil {
			if !strings.Contains(err.Error(), "not found") && !strings.Contains(err.Error(), "has active endpoints") {
				return sum, fmt.Errorf("reap network %s: %w", id, err)
			}
		}
		sum.Networks = append(sum.Networks, id)
	}
	return sum, nil
}

// labeledIDs lists container or network IDs matching label.
func labeledIDs(ctx context.Context, kind, label string) ([]string, error) {
	var args []string
	switch kind {
	case "container":
		args = []string{"ps", "-aq", "--filter", "label=" + label}
	case "network":
		args = []string{"network", "ls", "-q", "--filter", "label=" + label}
	default:
		return nil, fmt.Errorf("labeledIDs: unknown kind %q", kind)
	}
	out, err := runDocker(ctx, 0, args...)
	if err != nil {
		return nil, err
	}
	var ids []string
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		id := strings.TrimSpace(sc.Text())
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}
