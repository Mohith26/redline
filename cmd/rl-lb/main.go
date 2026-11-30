// Package main is the Redline load balancer.
package main

import (
	"fmt"
	"os"

	"github.com/Mohith26/redline/internal/version"
)

func main() {
	fmt.Fprintf(os.Stderr, "rl-lb %s (not implemented)\n", version.String())
}
