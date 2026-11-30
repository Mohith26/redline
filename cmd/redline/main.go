// Package main is the Redline CLI.
package main

import (
	"errors"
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
  redline replay  <id>     load a replay bundle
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

// cmdRun handles `redline run <link>`.
func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	profile := fs.String("profile", "standard", "run profile: standard or fast")
	llmMode := fs.String("llm", "ollama", "llm mode: ollama, cassette, anthropic, openai")
	_ = profile
	_ = llmMode
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: redline run <link>")
	}
	return errors.New("not implemented yet (W0 scaffolding)")
}

func cmdCheck(args []string) error  { return errors.New("not implemented yet") }
func cmdBench(args []string) error  { return errors.New("not implemented yet") }
func cmdReplay(args []string) error { return errors.New("not implemented yet") }

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:7070", "listen address")
	if err := fs.Parse(args); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "redline serve: listening on http://%s\n", *addr)
	return api.Start(*addr)
}

func cmdMCP(args []string) error { return errors.New("not implemented yet") }
