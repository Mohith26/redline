// Command exportdemo writes static demo packs (recorded investigations the
// web app plays with no backend) into web/public/bundles, plus index.json
// and a results file with the numbers the index titles use.
//
//	go run ./internal/api/exportdemo -runs-dir <dir> -inv <id>[,<id>...] \
//	    -out web/public/bundles -results results/web_demo_bundles.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Mohith26/redline/internal/api"
)

func main() {
	runsDir := flag.String("runs-dir", "", "directory holding the recorded investigations")
	invs := flag.String("inv", "", "comma-separated investigation ids")
	out := flag.String("out", "web/public/bundles", "output directory")
	results := flag.String("results", "", "optional results/*.json to write with the sample values")
	flag.Parse()
	if *runsDir == "" || *invs == "" {
		fmt.Fprintln(os.Stderr, "exportdemo: -runs-dir and -inv are required")
		os.Exit(2)
	}
	var samples []api.DemoSample
	for _, id := range strings.Split(*invs, ",") {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		s, err := api.ExportPack(*runsDir, id, *out)
		if err != nil {
			fmt.Fprintln(os.Stderr, "exportdemo:", err)
			os.Exit(1)
		}
		fmt.Printf("exported %s (%s): %s\n", id, s.Target, s.Title)
		samples = append(samples, *s)
	}
	if err := api.WriteIndex(*out, samples); err != nil {
		fmt.Fprintln(os.Stderr, "exportdemo:", err)
		os.Exit(1)
	}
	if *results != "" {
		doc := map[string]any{
			"study":   "web_demo_bundles",
			"ts":      time.Now().UTC().Format(time.RFC3339),
			"command": "go run ./internal/api/exportdemo " + strings.Join(os.Args[1:], " "),
			"note":    "Values copied from the key trial of each exported investigation (measured rows and the judge's trial record). The web demo index titles use only these numbers.",
			"samples": samples,
		}
		b, _ := json.MarshalIndent(doc, "", "  ")
		if err := os.WriteFile(*results, append(b, '\n'), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "exportdemo:", err)
			os.Exit(1)
		}
	}
}
