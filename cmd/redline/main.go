// Package main is the Redline CLI.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/Mohith26/redline/internal/api"
	"github.com/Mohith26/redline/internal/version"
)

const usage = `redline - durability tester for backend services

Usage:
  redline run     <link>   build, fleet, investigate, report
  redline check            rerun .redline/scenarios.yaml as a CI gate
  redline bench            run the benchmark zoo
  redline replay  <path|id> load a replay bundle (file, investigation id, or finding id)
  redline serve            start the local web app
  redline mcp              run the MCP server
  redline version
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "redline:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Print(usage)
		return nil
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "version", "--version", "-v":
		fmt.Println(version.String())
		return nil
	case "help", "--help", "-h":
		fmt.Print(usage)
		return nil
	case "run":
		return cmdRun(rest)
	case "check":
		return cmdCheck(rest)
	case "bench":
		return cmdBench(rest)
	case "replay":
		return cmdReplay(rest)
	case "serve":
		return cmdServe(rest)
	case "mcp":
		return cmdMCP(rest)
	default:
		fmt.Print(usage)
		return fmt.Errorf("unknown command: %s", cmd)
	}
}

// cmdRun handles `redline run <link>`. Implementation lives in run.go so
// the surface of main.go stays small.
func cmdRun(args []string) error { return cmdRunImpl(args) }

func cmdBench(args []string) error { return cmdBenchImpl(args) }

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:7070", "listen address host:port")
	port := fs.Int("port", 0, "listen port (overrides --addr when >0)")
	host := fs.String("host", "127.0.0.1", "listen host (combined with --port)")
	runsDir := fs.String("runs-dir", "", "directory containing per-investigation run bundles (served by /api/runs/<id>)")
	rootDir := fs.String("root-dir", "", "repository root (defaults to cwd; used to locate bench/targets and results)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	listen := *addr
	if *port > 0 {
		listen = fmt.Sprintf("%s:%d", *host, *port)
	}
	fmt.Fprintf(os.Stderr, "redline serve: listening on http://%s\n", listen)
	return api.StartWith(listen, api.Options{RootDir: *rootDir, RunsDir: *runsDir})
}
