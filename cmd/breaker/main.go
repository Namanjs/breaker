package main

import (
	"fmt"
	"io"
	"os"

	"github.com/Namanjs/breaker/internal/config"
)

const usage = `Usage: breaker <command>

Commands:
  serve              Run the gateway
  store-mcp          Run the store MCP server
  setup              Set up Breaker
  verify-flagsmith   Verify Flagsmith configuration
  help, -h           Show this help
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, usage)
		return 0
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	case "serve", "store-mcp", "setup", "verify-flagsmith":
		if _, err := config.Load(); err != nil {
			fmt.Fprintf(stderr, "breaker %s: %v\n", args[0], err)
			return 1
		}
		fmt.Fprintf(stdout, "breaker %s will be wired in a later milestone.\n", args[0])
		return 0
	default:
		fmt.Fprintf(stderr, "breaker: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}
