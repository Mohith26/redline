// replay.go implements `redline replay <path|id>`.
// The argument is a bundle path, an investigation id (its first finding's
// bundle under --runs-dir), or a finding id. It loads a replay bundle via internal/replay and prints a short sanity
// summary: phases, verdict (if stashed in events), frame and event counts.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Mohith26/redline/internal/replay"
)

func cmdReplay(args []string) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	runsDir := fs.String("runs-dir", "runs", "runs directory used to resolve an investigation or finding id")
	// Allow the flag after the positional argument too.
	var pos []string
	var flags []string
	for i := 0; i < len(args); i++ {
		if strings.HasPrefix(args[i], "-") {
			flags = append(flags, args[i])
			if !strings.Contains(args[i], "=") && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, args[i])
	}
	if err := fs.Parse(flags); err != nil {
		return err
	}
	if len(pos) < 1 {
		return errors.New("usage: redline replay <bundle-path | investigation-id | finding-id> [--runs-dir runs]")
	}
	path, err := resolveReplayArg(pos[0], *runsDir)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	b, err := replay.Load(f)
	if err != nil {
		return fmt.Errorf("load %s: %w", path, err)
	}
	fmt.Printf("replay bundle %s\n", path)
	fmt.Printf("  version=%d run_id=%s\n", b.Version, b.RunID)
	fmt.Printf("  topology: nodes=%d edges=%d\n", len(b.Topology.Nodes), len(b.Topology.Edges))
	fmt.Printf("  frames=%d tick_hz=%g goodput_samples=%d events=%d\n",
		len(b.Frames), b.TickHz, len(b.Goodput), len(b.Events))
	// Print event timeline (trigger_on / trigger_off bands define the hero
	// visualisation in the finding page).
	for _, e := range b.Events {
		fmt.Printf("  event t=%.2f kind=%s label=%q\n", e.T, e.Kind, e.Label)
	}
	return nil
}

// resolveReplayArg maps a bundle path, an investigation id, or a finding id
// to a replay bundle path.
func resolveReplayArg(arg, runsDir string) (string, error) {
	if st, err := os.Stat(arg); err == nil && !st.IsDir() {
		return arg, nil
	}
	if !validID.MatchString(arg) {
		return "", fmt.Errorf("%s: no such bundle file, and not a valid id", arg)
	}
	// Investigation id: its finding bundles, first by name.
	if m, _ := filepath.Glob(filepath.Join(runsDir, arg, "finding-*.replay.json.gz")); len(m) > 0 {
		sort.Strings(m)
		return m[0], nil
	}
	// Finding id (with or without the finding- prefix).
	fid := strings.TrimPrefix(arg, "finding-")
	if m, _ := filepath.Glob(filepath.Join(runsDir, "*", "finding-"+fid+".replay.json.gz")); len(m) > 0 {
		sort.Strings(m)
		return m[0], nil
	}
	return "", fmt.Errorf("%s: not a bundle file, and no replay bundle for that investigation or finding id under %s", arg, runsDir)
}
