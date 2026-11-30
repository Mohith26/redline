// Package main is the Redline open-loop traffic generator.
package main

import (
	"fmt"
	"os"

	"github.com/Mohith26/redline/internal/version"
)

func main() {
	fmt.Fprintf(os.Stderr, "rl-load %s (not implemented)\n", version.String())
}
