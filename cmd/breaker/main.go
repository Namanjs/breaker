package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Namanjs/breaker/internal/api"
	"github.com/Namanjs/breaker/internal/config"
	"github.com/Namanjs/breaker/internal/copilot"
	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
	"github.com/Namanjs/breaker/internal/llm"
	"github.com/Namanjs/breaker/internal/mcp"
	"github.com/Namanjs/breaker/internal/runner"
	"github.com/Namanjs/breaker/internal/seed"
)

const usage = `Usage: breaker <command>

Commands:
  serve              Run the gateway
  store-mcp          Run the store MCP server
  setup [--db-only | --external]  Prepare Postgres and provision Flagsmith
  demo <infra.jsonl> <notify.jsonl>  Run the single-operator external walkthrough
  demo propose       Run baseline traffic and draft a review (author token)
  demo approve <review-id> <baseline-run-id> <infra.jsonl> <notify.jsonl>
                     Inspect, approve, rerun, and verify a review (approver token)
  demo verify <deployment-id> <baseline-run-id> <infra.jsonl> <notify.jsonl>
                     Rerun post-publish live workflow and verification on an applied deployment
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
		external := args[0] == "setup" && len(args) == 2 && args[1] == "--external"
		if len(args) != 1 && !dbOnly && !external {
			fmt.Fprintf(stderr, "breaker %s: unexpected arguments\n\n%s", args[0], usage)
			return 2
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		if err := runSetupCommand(ctx, args[0], dbOnly, external, stdout); err != nil {
			fmt.Fprintf(stderr, "breaker %s: %v\n", args[0], err)
			return 1
		}
		return 0
	case "demo":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		var err error
		switch {
		case len(args) == 2 && args[1] == "propose":
			err = runExternalDemoPropose(ctx, stdout)
		case len(args) == 6 && args[1] == "approve":
			err = runExternalDemoApprove(ctx, os.Stdin, stdout, args[2], args[3], args[4], args[5])
		case len(args) == 6 && args[1] == "verify":
			err = runExternalDemoVerify(ctx, stdout, args[2], args[3], args[4], args[5])
		case len(args) == 3:
			err = runExternalDemo(ctx, os.Stdin, stdout, args[1], args[2])
		default:
			fmt.Fprint(stderr, usage)
			return 2
		}
		if err != nil {
			fmt.Fprintf(stderr, "breaker demo: %v\n", err)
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

func runSetupCommand(ctx context.Context, command string, dbOnly, external bool, stdout io.Writer) error {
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
	if external {
		summary, err := management.EnsureExternalDemoSchema(ctx)
		if err != nil {
			return err
		}
		return report.Encode(summary)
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
	if command == "store-mcp" {
		// Database-only startup: avoid loading .env so store-mcp never inherits unrelated secrets.
		store, err := db.New(ctx, config.DatabaseURLFromEnv())
		if err != nil {
			return err
		}
		defer store.Close()
		if err := store.Migrate(ctx); err != nil {
			return err
		}
		err = mcp.RunStoreServer(ctx, store)
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if err := cfg.RequireFlagsmithServerKey(); err != nil {
		return err
	}

	store, err := db.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		return err
	}
	return serve(ctx, cfg, store)
}

func serve(ctx context.Context, cfg config.Config, store *db.Store) (err error) {
	startup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	edge := flagsmith.NewEdgeClient(cfg.FlagsmithEdgeURL, cfg.FlagsmithServerKey)
	bundledStore := len(cfg.Upstreams) == 0 && strings.TrimSpace(cfg.UpstreamCmd) == ""
	var resolver mcp.TraitResolver = mcp.HeaderAndArgResolver{}
	if bundledStore {
		resolver = mcp.CompositeTraitResolver{resolver, mcp.RecordTraitResolver{Store: store}}
	}
	broker := api.NewSSEBroker()
	defer broker.Close()
	gateway, err := mcp.NewGateway(startup, cfg, store, edge, resolver, broker.Publish)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, gateway.Close()) }()

	poller := mcp.NewPoller(gateway, 0)
	defer poller.Close()
	gateway.AttachPoller(poller)
	if err := poller.SyncNow(startup); err != nil {
		return fmt.Errorf("initial Flagsmith sync: %w", err)
	}

	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	connectHost := cfg.Host
	if connectHost == "0.0.0.0" || connectHost == "::" || connectHost == "" {
		connectHost = "127.0.0.1"
	}
	var support *llm.Client
	if cfg.SupportLLMAPIKey != "" {
		support = llm.NewClient(cfg.SupportLLMBaseURL, cfg.SupportLLMAPIKey, cfg.SupportLLMModel)
	}
	demo := runner.New(runner.Options{
		Endpoint:     "http://" + net.JoinHostPort(connectHost, strconv.Itoa(cfg.Port)) + "/mcp",
		Poller:       poller,
		Store:        store,
		LLM:          support,
		Publish:      broker.Publish,
		ClientToken:  cfg.DemoClientToken,
		AuthRequired: len(cfg.ClientTokens) > 0,
	})
	defer demo.Close()
	protectedTools := cfg.ProtectedTools
	if bundledStore && len(protectedTools) == 0 {
		protectedTools = []string{"read_data", "send_message"}
	}
	console := &api.Server{
		Store:          store,
		Edge:           edge,
		Gateway:        gateway.HTTPHandler(),
		Poller:         poller,
		Broker:         broker,
		Runner:         demo,
		CORSOrigins:    cfg.CORSOrigins,
		OperatorTokens: cfg.OperatorTokens,
		ProtectedTools: protectedTools,
		ToolCatalog:    gateway.ToolCatalog,
	}
	if cfg.FlagsmithOrgAPIKey != "" {
		console.Management = flagsmith.NewManagementClient(cfg.FlagsmithAPIURL, cfg.FlagsmithOrgAPIKey, edge)
	}
	if cfg.CopilotLLMAPIKey != "" {
		console.Assistant = copilot.NewRuleAssistant(llm.NewClient(cfg.CopilotLLMBaseURL, cfg.CopilotLLMAPIKey, cfg.CopilotLLMModel))
	}

	requests, cancelRequests := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelRequests()
	server := &http.Server{
		BaseContext: func(net.Listener) context.Context { return requests },
		Addr:        addr, Handler: console.Handler(), ReadHeaderTimeout: 5 * time.Second,
	}
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.ListenAndServe() }()
	select {
	case err := <-serverDone:
		return err
	case <-ctx.Done():
		demo.Close()
		cancelRequests()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			return errors.Join(err, server.Close())
		}
		return nil
	}
}
