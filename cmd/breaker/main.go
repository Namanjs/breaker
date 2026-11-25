package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Namanjs/breaker/internal/config"
	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
	"github.com/Namanjs/breaker/internal/mcp"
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
		if len(args) != 1 {
			fmt.Fprintf(stderr, "breaker %s: unexpected arguments\n\n%s", args[0], usage)
			return 2
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := runServerCommand(ctx, args[0]); err != nil {
			fmt.Fprintf(stderr, "breaker %s: %v\n", args[0], err)
			return 1
		}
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

func runServerCommand(ctx context.Context, command string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if command == "serve" {
		if err := cfg.RequireFlagsmithServerKey(); err != nil {
			return err
		}
	}

	store, err := db.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		return err
	}
	if command == "store-mcp" {
		err := mcp.RunStoreServer(ctx, store)
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
	return serve(ctx, cfg, store)
}

func serve(ctx context.Context, cfg config.Config, store *db.Store) (err error) {
	startup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	edge := flagsmith.NewEdgeClient(cfg.FlagsmithEdgeURL, cfg.FlagsmithServerKey)
	var resolver mcp.TraitResolver = mcp.HeaderAndArgResolver{}
	if strings.TrimSpace(cfg.UpstreamCmd) == "" {
		resolver = mcp.CompositeTraitResolver{resolver, mcp.OrderTraitResolver{Store: store}}
	}
	gateway, err := mcp.NewGateway(startup, cfg, store, edge, resolver, nil)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, gateway.Close()) }()

	poller := mcp.NewPoller(gateway, 0)
	defer poller.Close()
	if err := poller.SyncNow(startup); err != nil {
		return fmt.Errorf("initial Flagsmith sync: %w", err)
	}

	mux := http.NewServeMux()
	mux.Handle("/mcp", gateway.HTTPHandler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /api/flagsmith/state", func(w http.ResponseWriter, r *http.Request) {
		_, doc, err := edge.FetchEnvironmentDocument(r.Context())
		if err != nil {
			slog.Warn("fetch Flagsmith state", "error", err)
			http.Error(w, "Flagsmith state unavailable", http.StatusBadGateway)
			return
		}
		writeJSON(w, doc.Summary())
	})
	mux.HandleFunc("GET /api/traces", func(w http.ResponseWriter, r *http.Request) {
		runs, err := store.ListRunsWithCalls(r.Context(), r.URL.Query().Get("source"))
		if err != nil {
			slog.Error("list traces", "error", err)
			http.Error(w, "traces unavailable", http.StatusInternalServerError)
			return
		}
		writeJSON(w, runs)
	})

	server := &http.Server{
		Addr: fmt.Sprintf("127.0.0.1:%d", cfg.Port), Handler: mux, ReadHeaderTimeout: 5 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.ListenAndServe() }()
	select {
	case err := <-serverDone:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			return errors.Join(err, server.Close())
		}
		return nil
	}
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Warn("write HTTP response", "error", err)
	}
}
