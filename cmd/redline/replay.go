// replay.go implements `redline replay <path>`.
// It loads a replay bundle via internal/replay and prints a short sanity
// summary: phases, verdict (if stashed in events), frame and event counts.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/Mohith26/redline/internal/replay"
)

func cmdReplay(args []string) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: redline replay <path>")
	}
	path := fs.Arg(0)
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
