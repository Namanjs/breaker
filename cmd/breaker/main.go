package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Namanjs/breaker/internal/config"
	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
	"github.com/Namanjs/breaker/internal/seed"
)

const usage = `Usage: breaker <command>

Commands:
  serve              Run the gateway
  store-mcp          Run the store MCP server
  setup [--db-only]  Migrate and seed Postgres, then provision Flagsmith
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
	case "setup", "verify-flagsmith":
		dbOnly := args[0] == "setup" && len(args) == 2 && args[1] == "--db-only"
		if len(args) != 1 && !dbOnly {
			fmt.Fprintf(stderr, "breaker %s: unexpected arguments\n\n%s", args[0], usage)
			return 2
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		if err := runSetupCommand(ctx, args[0], dbOnly, stdout); err != nil {
			fmt.Fprintf(stderr, "breaker %s: %v\n", args[0], err)
			return 1
		}
		return 0
	case "serve", "store-mcp":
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

func runSetupCommand(ctx context.Context, command string, dbOnly bool, stdout io.Writer) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	var management *flagsmith.ManagementClient
	if !dbOnly {
		if err := errors.Join(cfg.RequireFlagsmithServerKey(), cfg.RequireFlagsmithOrgKey()); err != nil {
			return err
		}
		edge := flagsmith.NewEdgeClient(cfg.FlagsmithEdgeURL, cfg.FlagsmithServerKey)
		management = flagsmith.NewManagementClient(cfg.FlagsmithAPIURL, cfg.FlagsmithOrgAPIKey, edge)
	}
	report := json.NewEncoder(stdout)
	report.SetIndent("", "  ")
	if command == "verify-flagsmith" {
		verified, err := management.VerifyLive(ctx)
		if err != nil {
			return err
		}
		return report.Encode(verified)
	}

	store, err := db.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		return err
	}
	counts, err := seed.SeedAll(ctx, store)
	if err != nil {
		return err
	}
	result := struct {
		Database  seed.Counts                   `json:"database"`
		Flagsmith *flagsmith.EnvironmentSummary `json:"flagsmith,omitempty"`
	}{Database: counts}
	if management == nil {
		return report.Encode(result)
	}
	result.Flagsmith, err = management.EnsureBaselineSchema(ctx)
	if err != nil {
		return errors.Join(err, report.Encode(result))
	}
	return report.Encode(result)
}
