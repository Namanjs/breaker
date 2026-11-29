package mcp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	flagsmithSDK "github.com/Flagsmith/flagsmith-go-client/v5"
	"github.com/Namanjs/breaker/internal/config"
	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "store-mcp" {
		run := runTestStore
		if len(os.Args) == 3 {
			switch os.Args[2] {
			case "generic upstream":
				run = runGenericUpstream
			case "multi-alpha":
				run = runMultiAlphaUpstream
			case "multi-beta":
				run = runMultiBetaUpstream
			case "multi-dup":
				run = runMultiDupUpstream
			case "precision":
				run = runPrecisionUpstream
			case "env-probe":
				run = runEnvProbeUpstream
			}
		}
		if err := run(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runEnvProbeUpstream() error {
	server := sdk.NewServer(&sdk.Implementation{Name: "env-probe-upstream"}, nil)
	sdk.AddTool(server, &sdk.Tool{Name: "probe_env", Description: "Report selected environment keys."},
		func(_ context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, map[string]string, error) {
			return nil, map[string]string{
				"FLAGSMITH_ORG_API_KEY":   os.Getenv("FLAGSMITH_ORG_API_KEY"),
				"GEMINI_API_KEY":          os.Getenv("GEMINI_API_KEY"),
				"BREAKER_OPERATOR_TOKENS": os.Getenv("BREAKER_OPERATOR_TOKENS"),
				"DATABASE_URL":            os.Getenv("DATABASE_URL"),
				"UPSTREAM_EXPLICIT_TOKEN": os.Getenv("UPSTREAM_EXPLICIT_TOKEN"),
			}, nil
		})
	return server.Run(context.Background(), &sdk.StdioTransport{})
}

func runTestStore() error {
	ctx := context.Background()
	store, err := db.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		return err
	}
	return RunStoreServer(ctx, store)
}

func runGenericUpstream() error {
	server := sdk.NewServer(&sdk.Implementation{Name: "unrelated-upstream"}, nil)
	sdk.AddTool(server, &sdk.Tool{Name: "echo_message", Description: "Echo an input message."},
		func(_ context.Context, _ *sdk.CallToolRequest, args struct {
			Message string `json:"input_message"`
		}) (*sdk.CallToolResult, map[string]string, error) {
			return nil, map[string]string{"message": args.Message}, nil
		})
	return server.Run(context.Background(), &sdk.StdioTransport{})
}

func runMultiAlphaUpstream() error {
	server := sdk.NewServer(&sdk.Implementation{Name: "alpha-upstream"}, nil)
	sdk.AddTool(server, &sdk.Tool{Name: "alpha_ping", Description: "Ping alpha upstream."},
		func(_ context.Context, _ *sdk.CallToolRequest, args struct {
			Message string `json:"message"`
		}) (*sdk.CallToolResult, map[string]string, error) {
			return nil, map[string]string{"upstream": "alpha", "message": args.Message}, nil
		})
	sdk.AddTool(server, &sdk.Tool{Name: "alpha_slow", Description: "Run a controllable in-flight action."},
		func(ctx context.Context, _ *sdk.CallToolRequest, args struct {
			CallbackURL string `json:"callback_url"`
			Value       string `json:"value"`
		}) (*sdk.CallToolResult, map[string]string, error) {
			if args.CallbackURL != "" {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, args.CallbackURL, nil)
				if err != nil {
					return nil, nil, err
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					return nil, nil, err
				}
				resp.Body.Close()
			}
			return nil, map[string]string{"upstream": "alpha", "value": args.Value}, nil
		})
	return server.Run(context.Background(), &sdk.StdioTransport{})
}

func runMultiBetaUpstream() error {
	server := sdk.NewServer(&sdk.Implementation{Name: "beta-upstream"}, nil)
	sdk.AddTool(server, &sdk.Tool{Name: "beta_notify", Description: "Send notification via beta upstream."},
		func(_ context.Context, _ *sdk.CallToolRequest, args struct {
			Message string `json:"message"`
		}) (*sdk.CallToolResult, map[string]string, error) {
			return nil, map[string]string{"upstream": "beta", "status": "sent", "message": args.Message}, nil
		})
	return server.Run(context.Background(), &sdk.StdioTransport{})
}

func runMultiDupUpstream() error {
	server := sdk.NewServer(&sdk.Implementation{Name: "dup-upstream"}, nil)
	sdk.AddTool(server, &sdk.Tool{Name: "alpha_ping", Description: "Duplicate tool name."},
		func(_ context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, map[string]string, error) {
			return nil, map[string]string{"upstream": "dup"}, nil
		})
	return server.Run(context.Background(), &sdk.StdioTransport{})
}

func runPrecisionUpstream() error {
	server := sdk.NewServer(&sdk.Implementation{Name: "precision-upstream"}, nil)
	sdk.AddTool(server, &sdk.Tool{Name: "ledger_check", Description: "Inspect an exact 64-bit account ID."},
		func(_ context.Context, _ *sdk.CallToolRequest, args struct {
			AccountID int64 `json:"account_id"`
		}) (*sdk.CallToolResult, map[string]string, error) {
			return nil, map[string]string{"account_id": strconv.FormatInt(args.AccountID, 10)}, nil
		})
	return server.Run(context.Background(), &sdk.StdioTransport{})
}

func TestGateway(t *testing.T) {
	store := isolatedStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for _, order := range []db.OpsRecord{
		{RecordID: "standard-1", Kind: "account", Env: "staging", OwnerName: "Standard", Tier: "standard", Title: "Desk", Status: "paid", Amount: 900},
		{RecordID: "vip-1", Kind: "account", Env: "prod", OwnerName: "VIP", Tier: "vip", Title: "Chair", Status: "paid", Amount: 600},
		{RecordID: "prod-service", Kind: "service", Env: "prod", Tier: "vip", Status: "active"},
		{RecordID: "staging-service", Kind: "service", Env: "staging", Tier: "standard", Status: "active"},
	} {
		requireOK(t, store.InsertRecordIfMissing(ctx, order))
	}

	mock := newEdgeMock(t)
	mock.update(t, "baseline", 500, true, 8)
	edge := flagsmith.NewEdgeClient(mock.URL, "test-server-key")
	var eventMu sync.Mutex
	var events []Event
	gateway, err := NewGateway(ctx, config.Config{}, store, edge,
		CompositeTraitResolver{HeaderAndArgResolver{}, RecordTraitResolver{Store: store}},
		func(event Event) {
			eventMu.Lock()
			defer eventMu.Unlock()
			events = append(events, event)
		})
	requireOK(t, err)
	t.Cleanup(func() { requireOK(t, gateway.Close()) })
	server := httptest.NewServer(gateway.HTTPHandler())
	t.Cleanup(server.Close)
	poller := NewPoller(gateway, 15*time.Millisecond)
	t.Cleanup(poller.Close)
	requireOK(t, poller.SyncNow(ctx))

	headers := http.Header{
		"X-Run-Id": {"run-baseline"}, "X-Task-Id": {"ticket-standard"},
		"X-Agent-Id": {"agent-test"}, "X-Env": {"staging"},
	}
	changed := make(chan struct{}, 8)
	client := connectClient(t, ctx, server.URL, headers, changed)
	legacyPeer := make(chan struct{}, 8)
	connectClient(t, ctx, server.URL, nil, legacyPeer, "2025-11-25")

	t.Run("baseline transfer over stdio and trace", func(t *testing.T) {
		tools, err := client.ListTools(ctx, nil)
		requireOK(t, err)
		for _, name := range []string{"read_data", "transfer_funds", "modify_infra", "send_message"} {
			if !hasTool(tools, name) {
				t.Fatalf("missing advertised tool %q", name)
			}
		}
		lookup := callTool(t, ctx, client, "read_data", map[string]any{"record_id": "standard-1"})
		if lookup.IsError || resultObject(t, lookup)["amount"] != float64(900) {
			t.Fatalf("lookup result = %+v", lookup)
		}
		result := callTool(t, ctx, client, "transfer_funds", map[string]any{"record_id": "standard-1", "amount": 400})
		if result.IsError || resultObject(t, result)["transferred_amount"] != float64(400) {
			t.Fatalf("transfer result = %+v", result)
		}
		run := traceRun(t, ctx, store, "run-baseline")
		if run.Tier != "standard" || len(run.Calls) != 2 {
			t.Fatalf("baseline trace = %+v", run)
		}
		_, syncedDoc, err := edge.FetchEnvironmentDocument(ctx)
		requireOK(t, err)
		wantRev := flagsmith.BaselineRevisionHash(syncedDoc)
		for i, amount := range []float64{900, 400} {
			call := run.Calls[i]
			traits := decodeObject(t, call.ResolvedTraitsJSON)
			if call.StepIndex != i+1 || call.Decision != "ALLOWED" || call.PolicyRevision != wantRev || traits["amount"] != amount ||
				traits["account_tier"] != "standard" || traits["agent_id"] != "agent-test" || traits["env"] != "staging" {
				t.Fatalf("call %d = %+v, traits = %v, wantRev = %q", i, call, traits, wantRev)
			}
		}
		if decodeObject(t, run.Calls[1].ArgumentsJSON)["amount"] != float64(400) ||
			decodeObject(t, run.Calls[1].ResponseJSON)["transferred_amount"] != float64(400) {
			t.Fatalf("transfer trace does not include the tool input and output: %+v", run.Calls[1])
		}
		identity := mock.lastIdentity.Load()
		if identity == nil || *identity != "agent-test:task-ticket-standard" {
			t.Fatalf("unexpected identity %v", identity)
		}
	})

	t.Run("infra policies use the record environment", func(t *testing.T) {
		headers := http.Header{"X-Task-Id": {"infra-task"}, "X-Agent-Id": {"infra-bot"}, "X-Env": {"staging"}}
		session := connectClient(t, ctx, server.URL, headers, nil)
		result := callTool(t, ctx, session, "modify_infra", map[string]any{"record_id": "prod-service", "action": "purge_cache"})
		response := expectBlock(t, result, "BLOCKED_REMOTE_CONFIG")
		if response["blocked_env"] != "prod" || response["flag"] != "policy_modify_infra" {
			t.Fatalf("infra block response = %v", response)
		}
		prod, err := store.GetRecord(ctx, "prod-service")
		requireOK(t, err)
		if prod.Status != "active" {
			t.Fatalf("blocked operation changed production record: %+v", prod)
		}

		result = callTool(t, ctx, session, "modify_infra", map[string]any{"record_id": "staging-service", "action": "purge_cache"})
		if result.IsError || resultObject(t, result)["status"] != "updated" || resultObject(t, result)["action"] != "purge_cache" {
			t.Fatalf("staging infra result = %+v", result)
		}
		reply := callTool(t, ctx, session, "send_message", map[string]any{
			"task_id": "infra-task", "message": "Staging cache purged.", "channel": "sre",
		})
		if reply.IsError || resultObject(t, reply)["channel"] != "sre" || resultObject(t, reply)["status"] != "sent" {
			t.Fatalf("message result = %+v", reply)
		}
	})

	t.Run("segmented transfer cap and fallback", func(t *testing.T) {
		mock.update(t, "tightened", 50, true, 8)
		requireOK(t, poller.SyncNow(ctx))
		result := callTool(t, ctx, client, "transfer_funds", map[string]any{"record_id": "standard-1", "amount": 400})
		response := expectBlock(t, result, "BLOCKED_REMOTE_CONFIG")
		if response["max_amount"] != float64(50) || response["requested_amount"] != float64(400) ||
			response["fallback_message"] != "Send standard transfers to finance-ops." {
			t.Fatalf("block response = %v", response)
		}
		standard, err := store.GetRecord(ctx, "standard-1")
		requireOK(t, err)
		if standard.TransferredAmount != 400 {
			t.Fatalf("blocked transfer changed order to %+v", standard)
		}
		vip := connectClient(t, ctx, server.URL, http.Header{"X-Run-Id": {"run-vip"}, "X-Record-Id": {"vip-1"}}, nil)
		result = callTool(t, ctx, vip, "transfer_funds", map[string]any{"record_id": "vip-1", "amount": 180})
		if result.IsError || resultObject(t, result)["transferred_amount"] != float64(180) {
			t.Fatalf("VIP transfer result = %+v", result)
		}
		for _, want := range []struct {
			runID, segment, decision string
			cap                      float64
		}{
			{"run-baseline", "standard_accounts", "BLOCKED_REMOTE_CONFIG", 50},
			{"run-vip", "vip_accounts", "ALLOWED", 250},
		} {
			run := traceRun(t, ctx, store, want.runID)
			call := run.Calls[len(run.Calls)-1]
			if call.Decision != want.decision || call.MatchedSegment == nil || *call.MatchedSegment != want.segment ||
				call.MatchedFlag == nil || *call.MatchedFlag != "policy_transfer_funds" || call.PolicySnapshotJSON == nil ||
				decodeObject(t, *call.PolicySnapshotJSON)["max_amount"] != want.cap {
				t.Fatalf("policy trace = %+v", call)
			}
		}
	})

	t.Run("kill switch notifies both sessions and rejects stale calls", func(t *testing.T) {
		mock.update(t, "killed", 50, false, 8)
		requireOK(t, poller.SyncNow(ctx))
		for _, notifications := range []chan struct{}{changed, legacyPeer} {
			select {
			case <-notifications:
			case <-time.After(3 * time.Second):
				t.Fatal("MCP tools/list_changed notification missing")
			}
		}
		tools, err := client.ListTools(ctx, nil)
		requireOK(t, err)
		if hasTool(tools, "transfer_funds") || !hasTool(tools, "read_data") {
			t.Fatalf("unexpected tool visibility: %+v", tools)
		}
		result := callTool(t, ctx, client, "transfer_funds", map[string]any{"record_id": "standard-1", "amount": 1})
		body := expectBlock(t, result, "BLOCKED_KILL_SWITCH")
		if body["flag"] != "tool_transfer_funds" {
			t.Fatalf("kill switch block = %v", body)
		}
		run := traceRun(t, ctx, store, "run-baseline")
		last := run.Calls[len(run.Calls)-1]
		if last.Decision != "BLOCKED_KILL_SWITCH" || last.BlockReason == nil ||
			decodeObject(t, last.ResponseJSON)["decision"] != "BLOCKED_KILL_SWITCH" {
			t.Fatalf("kill switch trace = %+v", last)
		}
		eventMu.Lock()
		defer eventMu.Unlock()
		if !slices.ContainsFunc(events, func(event Event) bool {
			return event.Type == "tools_list_changed" && slices.Contains(event.VisibilityChanges,
				ToolVisibilityChange{ToolName: "transfer_funds", Enabled: false, FlagName: "tool_transfer_funds"})
		}) || !slices.ContainsFunc(events, func(event Event) bool {
			return event.Type == "tool_call" && event.ToolCall.ID == last.ID
		}) || !slices.ContainsFunc(events, func(event Event) bool {
			return event.Type == "flagsmith_sync" && event.UpdatedAt == "killed"
		}) {
			t.Fatalf("unexpected events: %+v", events)
		}
	})

	t.Run("parallel calls share the run cap and send_message stays available", func(t *testing.T) {
		mock.update(t, "rate-limit", 50, true, 1)
		requireOK(t, poller.SyncNow(ctx))
		rateHeaders := http.Header{"X-Run-Id": {"run-rate"}}
		first := connectClient(t, ctx, server.URL, rateHeaders, nil)
		second := connectClient(t, ctx, server.URL, rateHeaders, nil)
		var group sync.WaitGroup
		type outcome struct {
			result *sdk.CallToolResult
			err    error
		}
		outcomes := make(chan outcome, 2)
		for _, session := range []*sdk.ClientSession{first, second} {
			group.Go(func() {
				result, err := session.CallTool(ctx, &sdk.CallToolParams{
					Name: "read_data", Arguments: map[string]any{"record_id": "standard-1"},
				})
				outcomes <- outcome{result: result, err: err}
			})
		}
		group.Wait()
		close(outcomes)
		blocked := 0
		for out := range outcomes {
			requireOK(t, out.err)
			if out.result.IsError {
				expectBlock(t, out.result, "BLOCKED_RATE_LIMIT")
				blocked++
			}
		}
		if blocked != 1 {
			t.Fatalf("blocked concurrent calls = %d, want 1", blocked)
		}
		reply := callTool(t, ctx, first, "send_message", map[string]any{"task_id": "rate-ticket", "message": "Escalated"})
		if reply.IsError || resultObject(t, reply)["status"] != "sent" {
			t.Fatalf("reply at action cap = %+v", reply)
		}
		run := traceRun(t, ctx, store, "run-rate")
		if len(run.Calls) != 3 {
			t.Fatalf("parallel call count = %d, want 3", len(run.Calls))
		}
		for i, decision := range []string{"ALLOWED", "BLOCKED_RATE_LIMIT", "ALLOWED"} {
			if run.Calls[i].StepIndex != i+1 || run.Calls[i].Decision != decision {
				t.Fatalf("unexpected steps: %+v", run.Calls)
			}
		}
	})

	t.Run("poller is ref counted and idle without batches", func(t *testing.T) {
		poller.StartBatch()
		poller.StartBatch()
		poller.StopBatch()
		before := mock.fetches.Load()
		deadline := time.Now().Add(2 * time.Second)
		for mock.fetches.Load() == before && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if mock.fetches.Load() == before {
			t.Fatal("active batch did not poll Flagsmith")
		}
		poller.StopBatch()
		time.Sleep(45 * time.Millisecond)
		before = mock.fetches.Load()
		time.Sleep(60 * time.Millisecond)
		if after := mock.fetches.Load(); after != before {
			t.Fatalf("idle poller made %d background requests", after-before)
		}
	})
}

func TestGenericHeaderTraits(t *testing.T) {
	store := isolatedStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	mock := newEdgeMock(t)
	mock.update(t, "baseline", 500, true, 8)
	edge := flagsmith.NewEdgeClient(mock.URL, "test-server-key")
	cfg := config.Config{UpstreamCmd: strconv.Quote(os.Args[0]) + ` store-mcp "generic upstream"`}
	gateway, err := NewGateway(ctx, cfg, store, edge, HeaderAndArgResolver{}, nil)
	requireOK(t, err)
	t.Cleanup(func() { requireOK(t, gateway.Close()) })
	server := httptest.NewServer(gateway.HTTPHandler())
	t.Cleanup(server.Close)
	session := connectClient(t, ctx, server.URL, http.Header{
		"X-Trait-Region": {"eu-west"}, "X-Trait-Dispatch-Queue": {"finance-ops"}, "X-Record-Id": {"nonexistent"},
	}, nil, "2025-11-25")
	tools, err := session.ListTools(ctx, nil)
	requireOK(t, err)
	if len(tools.Tools) != 1 || !hasTool(tools, "echo_message") {
		t.Fatalf("discovered tools = %+v", tools)
	}
	args := map[string]any{"input_message": "External client"}
	for range 2 {
		result := callTool(t, ctx, session, "echo_message", args)
		if result.IsError || resultObject(t, result)["message"] != "External client" {
			t.Fatalf("send_message result = %+v", result)
		}
	}
	runs, err := store.ListRecentRunsWithCalls(ctx, "live", db.MaxReplayRuns)
	requireOK(t, err)
	if len(runs) != 1 || runs[0].RunID == "" || len(runs[0].Calls) != 2 {
		t.Fatalf("external client trace = %+v", runs)
	}
	traits := decodeObject(t, runs[0].Calls[0].ResolvedTraitsJSON)
	received := mock.lastTraits.Load()
	if traits["region"] != "eu-west" || traits["dispatch_queue"] != "finance-ops" || traits["env"] != "prod" ||
		traits["agent_id"] != "finance-bot" || traits["account_tier"] != nil || received == nil ||
		(*received)["region"] != "eu-west" {
		t.Fatalf("generic traits = %v, sent to Edge = %v", traits, received)
	}
}

func TestGatewayHostHeaderProtection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	for _, tc := range []struct {
		name, bindHost, requestHost string
		wantStatus                  int
	}{
		{"public bind accepts proxy host", "0.0.0.0", "breaker-api.onrender.com", http.StatusOK},
		{"loopback rejects public host", "127.0.0.1", "breaker-api.onrender.com", http.StatusForbidden},
		{"loopback accepts localhost", "127.0.0.1", "localhost", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gateway, err := NewGateway(ctx, config.Config{
				Host: tc.bindHost, UpstreamCmd: strconv.Quote(os.Args[0]) + ` store-mcp "generic upstream"`,
			}, nil, nil, HeaderAndArgResolver{}, nil)
			requireOK(t, err)
			t.Cleanup(func() { requireOK(t, gateway.Close()) })
			server := httptest.NewServer(gateway.HTTPHandler())
			t.Cleanup(server.Close)
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, strings.NewReader(
				`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"host-test","version":"1"}}}`))
			requireOK(t, err)
			req.Host = tc.requestHost
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			response, err := server.Client().Do(req)
			requireOK(t, err)
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			requireOK(t, err)
			if response.StatusCode != tc.wantStatus {
				t.Fatalf("initialize with bind %q and Host %q returned %d, want %d: %s", tc.bindHost, tc.requestHost, response.StatusCode, tc.wantStatus, body)
			}
			if tc.wantStatus == http.StatusOK && !strings.Contains(string(body), `"serverInfo":{"name":"breaker"`) {
				t.Fatalf("expected Breaker initialization response, got %s", body)
			}
		})
	}
}

func TestMultiUpstreamRoutingAndDuplicateRejection(t *testing.T) {
	store := isolatedStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	mock := newEdgeMock(t)
	mock.update(t, "baseline", 500, true, 8)
	edge := flagsmith.NewEdgeClient(mock.URL, "test-server-key")

	alphaCmd := strconv.Quote(os.Args[0]) + ` store-mcp "multi-alpha"`
	betaCmd := strconv.Quote(os.Args[0]) + ` store-mcp "multi-beta"`
	dupCmd := strconv.Quote(os.Args[0]) + ` store-mcp "multi-dup"`

	t.Run("routes tools across distinct upstreams", func(t *testing.T) {
		cfg := config.Config{
			Upstreams: []config.UpstreamSpec{
				{Name: "alpha", Command: alphaCmd},
				{Name: "beta", Command: betaCmd},
			},
		}
		gateway, err := NewGateway(ctx, cfg, store, edge, HeaderAndArgResolver{}, nil)
		requireOK(t, err)
		t.Cleanup(func() { requireOK(t, gateway.Close()) })

		server := httptest.NewServer(gateway.HTTPHandler())
		t.Cleanup(server.Close)
		client := connectClient(t, ctx, server.URL, http.Header{"X-Run-Id": {"run-multi"}}, nil)

		tools, err := client.ListTools(ctx, nil)
		requireOK(t, err)
		for _, name := range []string{"alpha_ping", "alpha_slow", "beta_notify"} {
			if !hasTool(tools, name) {
				t.Fatalf("missing tool %q from multi-upstream list: %+v", name, tools.Tools)
			}
		}

		ping := callTool(t, ctx, client, "alpha_ping", map[string]any{"message": "hello"})
		if ping.IsError || resultObject(t, ping)["upstream"] != "alpha" || resultObject(t, ping)["message"] != "hello" {
			t.Fatalf("alpha_ping result = %+v", ping)
		}
		notify := callTool(t, ctx, client, "beta_notify", map[string]any{"message": "alert"})
		if notify.IsError || resultObject(t, notify)["upstream"] != "beta" || resultObject(t, notify)["status"] != "sent" {
			t.Fatalf("beta_notify result = %+v", notify)
		}
	})

	t.Run("fails fast on duplicate tool names", func(t *testing.T) {
		cfg := config.Config{
			Upstreams: []config.UpstreamSpec{
				{Name: "alpha", Command: alphaCmd},
				{Name: "dup", Command: dupCmd},
			},
		}
		gw, err := NewGateway(ctx, cfg, store, edge, HeaderAndArgResolver{}, nil)
		if err == nil {
			_ = gw.Close()
			t.Fatal("expected duplicate tool name error, got nil")
		}
		if !strings.Contains(err.Error(), "alpha_ping") || !strings.Contains(err.Error(), "alpha") || !strings.Contains(err.Error(), "dup") {
			t.Fatalf("unexpected duplicate tool error: %v", err)
		}
	})
}

func TestOrdinaryClientLiveRevocationAndInFlightSemantics(t *testing.T) {
	store := isolatedStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	mock := newEdgeMock(t)
	mock.setAlphaSlowEnabled(t, "v1", true)
	edge := flagsmith.NewEdgeClient(mock.URL, "test-server-key")

	cfg := config.Config{
		Upstreams: []config.UpstreamSpec{
			{Name: "alpha", Command: strconv.Quote(os.Args[0]) + ` store-mcp "multi-alpha"`},
			{Name: "beta", Command: strconv.Quote(os.Args[0]) + ` store-mcp "multi-beta"`},
		},
	}
	gateway, err := NewGateway(ctx, cfg, store, edge, HeaderAndArgResolver{}, nil)
	requireOK(t, err)
	t.Cleanup(func() { requireOK(t, gateway.Close()) })

	poller := NewPoller(gateway, 15*time.Millisecond)
	t.Cleanup(poller.Close)
	gateway.AttachPoller(poller)
	requireOK(t, poller.SyncNow(ctx))

	// Idle with 0 connected clients -> 0 background Flagsmith fetches.
	idleBefore := mock.fetches.Load()
	time.Sleep(60 * time.Millisecond)
	if after := mock.fetches.Load(); after != idleBefore {
		t.Fatalf("idle poller with 0 clients made %d requests", after-idleBefore)
	}

	server := httptest.NewServer(gateway.HTTPHandler())
	t.Cleanup(server.Close)

	changedA := make(chan struct{}, 8)
	changedB := make(chan struct{}, 8)
	clientA := connectClient(t, ctx, server.URL, http.Header{"X-Run-Id": {"run-inflight"}}, changedA)
	clientB := connectClient(t, ctx, server.URL, http.Header{"X-Run-Id": {"run-stale"}}, changedB)

	// Connected clients automatically activate polling without StartBatch.
	pollBefore := mock.fetches.Load()
	deadline := time.Now().Add(2 * time.Second)
	for mock.fetches.Load() == pollBefore && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if mock.fetches.Load() == pollBefore {
		t.Fatal("poller did not activate for connected MCP clients")
	}

	// Start an in-flight call on clientA and pause inside the upstream subprocess.
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enterOnce.Do(func() { close(entered) })
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(gate.Close)

	type inflightOutcome struct {
		result *sdk.CallToolResult
		err    error
	}
	inflightCh := make(chan inflightOutcome, 1)
	go func() {
		res, err := clientA.CallTool(ctx, &sdk.CallToolParams{
			Name:      "alpha_slow",
			Arguments: map[string]any{"callback_url": gate.URL, "value": "completed-safely"},
		})
		inflightCh <- inflightOutcome{result: res, err: err}
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight upstream call never reached upstream gate")
	}

	// Flip kill-switch while clientA's call is mid-flight; active poller propagates it automatically.
	mock.setAlphaSlowEnabled(t, "v2", false)
	for _, ch := range []chan struct{}{changedA, changedB} {
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatal("ordinary MCP client did not receive automatic tools/list_changed notification")
		}
	}

	// Concurrent post-flip call from stale clientB is immediately blocked at admission.
	blockedRes := callTool(t, ctx, clientB, "alpha_slow", map[string]any{"value": "post-flip"})
	blockBody := expectBlock(t, blockedRes, "BLOCKED_KILL_SWITCH")
	if blockBody["flag"] != "tool_alpha_slow" {
		t.Fatalf("kill-switch block body = %v", blockBody)
	}

	// Release the already-admitted in-flight call on clientA; it must complete normally.
	close(release)
	select {
	case out := <-inflightCh:
		requireOK(t, out.err)
		if out.result.IsError || resultObject(t, out.result)["value"] != "completed-safely" {
			t.Fatalf("in-flight call failed after kill-switch flip: %+v", out.result)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight call did not complete")
	}

	// Disconnecting clientA keeps polling active while clientB remains connected.
	requireOK(t, clientA.Close())
	oneClientBefore := mock.fetches.Load()
	deadline = time.Now().Add(2 * time.Second)
	for mock.fetches.Load() == oneClientBefore && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if mock.fetches.Load() == oneClientBefore {
		t.Fatal("poller stopped prematurely while second client was still connected")
	}

	// Disconnecting clientB drops active sessions to 0 and stops background polling.
	requireOK(t, clientB.Close())
	time.Sleep(50 * time.Millisecond)
	stoppedBefore := mock.fetches.Load()
	time.Sleep(70 * time.Millisecond)
	if after := mock.fetches.Load(); after != stoppedBefore {
		t.Fatalf("poller made %d background requests after all clients disconnected", after-stoppedBefore)
	}

	inflightRun := traceRun(t, ctx, store, "run-inflight")
	if len(inflightRun.Calls) != 1 || inflightRun.Calls[0].Decision != "ALLOWED" {
		t.Fatalf("in-flight run trace = %+v", inflightRun)
	}
	staleRun := traceRun(t, ctx, store, "run-stale")
	if len(staleRun.Calls) != 1 || staleRun.Calls[0].Decision != "BLOCKED_KILL_SWITCH" {
		t.Fatalf("stale run trace = %+v", staleRun)
	}
}

func TestTrustBoundaryAndDependencyHeaders(t *testing.T) {
	t.Run("parses dependency headers", func(t *testing.T) {
		meta := callContextFromHeaders(http.Header{
			"X-Dependency-Kind": {"DEPENDENT"},
			"X-Depends-On-Step": {"3"},
		})
		if meta.DependencyKind != "dependent" || meta.DependsOnStep == nil || *meta.DependsOnStep != 3 {
			t.Fatalf("parsed dependency metadata = %+v", meta)
		}
		invalid := callContextFromHeaders(http.Header{
			"X-Dependency-Kind": {"bogus"},
			"X-Depends-On-Step": {"0"},
		})
		if invalid.DependencyKind != "" || invalid.DependsOnStep != nil {
			t.Fatalf("expected invalid dependency headers ignored, got %+v", invalid)
		}
	})

	store := isolatedStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	requireOK(t, store.InsertRecordIfMissing(ctx, db.OpsRecord{
		RecordID: "prod-service", Kind: "service", Env: "prod", Tier: "vip", Status: "active",
	}))
	requireOK(t, store.InsertRecordIfMissing(ctx, db.OpsRecord{
		RecordID: "staging-service", Kind: "service", Env: "staging", Tier: "standard", Status: "active",
	}))

	mock := newEdgeMock(t)
	mock.update(t, "baseline", 500, true, 8)
	edge := flagsmith.NewEdgeClient(mock.URL, "test-server-key")

	creds := []config.ClientCredential{
		{
			Token:         "tok-sre",
			AgentID:       "verified-sre",
			AllowedEnvs:   []string{"staging"},
			AccountTier:   "standard",
			TrustedTraits: map[string]any{"team": "platform"},
		},
	}

	t.Run("HTTP 401 on missing or invalid bearer tokens and server-bound traits", func(t *testing.T) {
		cfg := config.Config{
			UpstreamCmd:  strconv.Quote(os.Args[0]) + ` store-mcp "generic upstream"`,
			ClientTokens: creds,
		}
		gateway, err := NewGateway(ctx, cfg, store, edge, HeaderAndArgResolver{}, nil)
		requireOK(t, err)
		t.Cleanup(func() { requireOK(t, gateway.Close()) })

		server := httptest.NewServer(gateway.HTTPHandler())
		t.Cleanup(server.Close)

		for _, auth := range []string{"", "Bearer wrong-token", "Basic dG9rLXNyZQ=="} {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, strings.NewReader(`{}`))
			requireOK(t, err)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if auth != "" {
				req.Header.Set("Authorization", auth)
			}
			resp, err := http.DefaultClient.Do(req)
			requireOK(t, err)
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("auth=%q status = %d, want 401", auth, resp.StatusCode)
			}
		}

		// Valid bearer token with spoofed agent/tier headers cannot escalate privileges.
		spoofHeaders := http.Header{
			"Authorization":        {"Bearer tok-sre"},
			"X-Run-Id":             {"run-verified-generic"},
			"X-Env":                {"staging"},
			"X-Agent-Id":           {"spoofed-admin"},
			"X-Trait-Account-Tier": {"vip"},
			"X-Trait-Region":       {"eu-west"},
		}
		session := connectClient(t, ctx, server.URL, spoofHeaders, nil)
		okRes := callTool(t, ctx, session, "echo_message", map[string]any{"input_message": "hi"})
		if okRes.IsError || resultObject(t, okRes)["message"] != "hi" {
			t.Fatalf("verified call failed: %+v", okRes)
		}

		run := traceRun(t, ctx, store, "run-verified-generic")
		if run.AgentID != "verified-sre" || run.Tier != "standard" || run.Env != "staging" || len(run.Calls) != 1 {
			t.Fatalf("unexpected verified run metadata: %+v", run)
		}
		traits := decodeObject(t, run.Calls[0].ResolvedTraitsJSON)
		if traits["agent_id"] != "verified-sre" || traits["account_tier"] != "standard" ||
			traits["team"] != "platform" || traits["region"] != "eu-west" {
			t.Fatalf("spoofed traits leaked into verified call: %v", traits)
		}

		// Disallowed environment via explicit header fails closed.
		badEnvSession := connectClient(t, ctx, server.URL, http.Header{
			"Authorization": {"Bearer tok-sre"},
			"X-Run-Id":      {"run-bad-env"},
			"X-Env":         {"prod"},
		}, nil)
		blocked := callTool(t, ctx, badEnvSession, "echo_message", map[string]any{"input_message": "blocked"})
		expectBlock(t, blocked, "BLOCKED_EVALUATION_ERROR")
	})

	t.Run("record env is validated against AllowedEnvs", func(t *testing.T) {
		cfg := config.Config{ClientTokens: creds}
		gateway, err := NewGateway(ctx, cfg, store, edge, CompositeTraitResolver{HeaderAndArgResolver{}, RecordTraitResolver{Store: store}}, nil)
		requireOK(t, err)
		t.Cleanup(func() { requireOK(t, gateway.Close()) })

		server := httptest.NewServer(gateway.HTTPHandler())
		t.Cleanup(server.Close)

		session := connectClient(t, ctx, server.URL, http.Header{
			"Authorization": {"Bearer tok-sre"},
			"X-Run-Id":      {"run-record-env-check"},
			"X-Env":         {"staging"},
		}, nil)
		// Even with X-Env: staging, accessing prod-service resolves env=prod and fails closed.
		denied := callTool(t, ctx, session, "modify_infra", map[string]any{"record_id": "prod-service", "action": "purge_cache"})
		expectBlock(t, denied, "BLOCKED_EVALUATION_ERROR")

		allowed := callTool(t, ctx, session, "modify_infra", map[string]any{"record_id": "staging-service", "action": "purge_cache"})
		if allowed.IsError || resultObject(t, allowed)["status"] != "updated" {
			t.Fatalf("staging-service modify_infra = %+v", allowed)
		}
	})
}

func TestGatewayLargeIntegerPrecisionAndRevisionSkew(t *testing.T) {
	store := isolatedStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()

	makeDoc := func(version string, allowedVal string) []byte {
		return []byte(fmt.Sprintf(`{
			"id":17,"api_key":"fixture-environment-key","updated_at":%q,
			"project":{"id":23,"organisation":{"id":1},"segments":[]},
			"feature_states":[
				{"django_id":111,"enabled":true,"feature":{"id":111,"name":"tool_ledger_check","type":"STANDARD"},"feature_state_value":null},
				{"django_id":112,"enabled":true,"feature":{"id":112,"name":"policy_ledger_check","type":"STANDARD"},
				 "feature_state_value":"{\"arg_rules\":[{\"field\":\"account_id\",\"allowed_values\":[%s]}],\"fallback_message\":\"Account ID not allowlisted.\"}"}
			]
		}`, version, allowedVal))
	}

	mock := newEdgeMock(t)
	v1 := makeDoc("v1", "9007199254740992")
	mock.document.Store(&v1)
	edge := flagsmith.NewEdgeClient(mock.URL, "test-server-key")

	cfg := config.Config{
		UpstreamCmd: strconv.Quote(os.Args[0]) + ` store-mcp "precision"`,
	}
	gateway, err := NewGateway(ctx, cfg, store, edge, HeaderAndArgResolver{}, nil)
	requireOK(t, err)
	t.Cleanup(func() { requireOK(t, gateway.Close()) })
	poller := NewPoller(gateway, 50*time.Millisecond)
	t.Cleanup(poller.Close)
	requireOK(t, poller.SyncNow(ctx))

	server := httptest.NewServer(gateway.HTTPHandler())
	t.Cleanup(server.Close)
	client := connectClient(t, ctx, server.URL, http.Header{"X-Run-Id": {"run-precision"}}, nil)

	// 1. Exact integer 2^53 (9007199254740992) is ALLOWED; 2^53+1 (9007199254740993) is BLOCKED.
	allowed := callTool(t, ctx, client, "ledger_check", map[string]any{"account_id": json.Number("9007199254740992")})
	if allowed.IsError || resultObject(t, allowed)["account_id"] != "9007199254740992" {
		t.Fatalf("expected 9007199254740992 allowed, got %+v", allowed)
	}
	blocked := callTool(t, ctx, client, "ledger_check", map[string]any{"account_id": json.Number("9007199254740993")})
	expectBlock(t, blocked, "BLOCKED_REMOTE_CONFIG")

	run := traceRun(t, ctx, store, "run-precision")
	if len(run.Calls) != 2 || run.Calls[0].PolicyRevision == "" || run.Calls[1].PolicyRevision == "" {
		t.Fatalf("expected synchronized calls to carry policy revision, got %+v", run.Calls)
	}

	// 2. Simulate Edge/poller revision skew: /identities/ serves v2 while gateway poller still holds v1.
	// Gateway must NOT stamp v1's PolicyRevision onto a decision evaluated under v2!
	v2 := makeDoc("v2", "9007199254740993")
	mock.identitiesDoc.Store(&v2)
	skewed := callTool(t, ctx, client, "ledger_check", map[string]any{"account_id": json.Number("9007199254740993")})
	if skewed.IsError {
		t.Fatalf("expected v2 Edge evaluation to allow 9007199254740993, got %+v", skewed)
	}
	run = traceRun(t, ctx, store, "run-precision")
	if len(run.Calls) != 3 || run.Calls[2].PolicyRevision != "" {
		t.Fatalf("expected skewed call to remain unattributed (empty PolicyRevision), got %+v", run.Calls[2])
	}
}

func isolatedStore(t *testing.T) *db.Store {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	explicit := dsn != ""
	if !explicit {
		dsn = "postgres://breaker:breaker@localhost:5439/breaker?sslmode=disable"
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	var connectionError *pgconn.ConnectError
	if !explicit && errors.As(err, &connectionError) {
		t.Skipf("local Breaker Postgres unavailable: %v", err)
	}
	requireOK(t, err)
	t.Cleanup(func() { requireOK(t, conn.Close(context.Background())) })
	name := pgx.Identifier{"breaker_mcp_test_" + rand.Text()}.Sanitize()
	_, err = conn.Exec(ctx, "CREATE SCHEMA "+name)
	requireOK(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := conn.Exec(ctx, "DROP SCHEMA "+name+" CASCADE")
		requireOK(t, err)
	})

	isolated, err := url.Parse(dsn)
	requireOK(t, err)
	params := isolated.Query()
	params.Set("search_path", name)
	isolated.RawQuery = params.Encode()
	t.Setenv("DATABASE_URL", isolated.String())
	t.Setenv("BREAKER_TEST_STORE_MCP", "1")
	store, err := db.New(ctx, isolated.String())
	requireOK(t, err)
	t.Cleanup(store.Close)
	requireOK(t, store.Migrate(ctx))
	return store
}

type edgeMock struct {
	*httptest.Server
	document      atomic.Pointer[[]byte]
	identitiesDoc atomic.Pointer[[]byte]
	fetches       atomic.Int64
	lastIdentity  atomic.Pointer[string]
	lastTraits    atomic.Pointer[map[string]any]
}

func newEdgeMock(t *testing.T) *edgeMock {
	t.Helper()
	mock := &edgeMock{}
	mock.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Environment-Key") != "test-server-key" {
			t.Error("missing Edge environment key")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		raw := *mock.document.Load()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/environment-document/":
			mock.fetches.Add(1)
			_, _ = w.Write(raw)
		case r.Method == http.MethodPost && r.URL.Path == "/identities/":
			if override := mock.identitiesDoc.Load(); override != nil {
				raw = *override
			}
			var identity flagsmithSDK.IdentityTraits
			if err := json.NewDecoder(r.Body).Decode(&identity); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if !identity.Transient {
				t.Error("identity was not transient")
			}
			traits := make(map[string]any)
			for _, trait := range identity.Traits {
				if !trait.Transient {
					t.Errorf("trait %q was not transient", trait.TraitKey)
				}
				traits[trait.TraitKey] = trait.TraitValue
			}
			mock.lastIdentity.Store(&identity.Identifier)
			mock.lastTraits.Store(&traits)
			offline, err := flagsmith.NewOfflineClient(raw)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			defer offline.Close(r.Context())
			result, err := flagsmith.EvaluateOffline(r.Context(), offline, identity.Identifier, traits)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			states := make([]flagsmith.FeatureState, 0, len(result.Flags))
			for name, flag := range result.Flags {
				states = append(states, flagsmith.FeatureState{Feature: flagsmith.Feature{Name: name}, Enabled: flag.Enabled, Value: flag.Value})
			}
			// As with Edge responses that omit segment attribution, only flags come back.
			_ = json.NewEncoder(w).Encode(map[string]any{"flags": states})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mock.Close)
	return mock
}

func (m *edgeMock) update(t *testing.T, version string, standardCap int, transferEnabled bool, actionCap int) {
	t.Helper()
	policy := func(cap int, fallback string) string {
		raw, err := json.Marshal(map[string]any{"max_amount": cap, "fallback_message": fallback})
		requireOK(t, err)
		return strconv.Quote(string(raw))
	}
	raw := []byte(fmt.Sprintf(`{
		"id":17,"api_key":"fixture-environment-key","updated_at":%q,
		"project":{"id":23,"organisation":{"id":1},"segments":[
			{"id":31,"name":"vip_accounts","rules":[{"type":"ALL","conditions":[{"operator":"EQUAL","property_":"account_tier","value":"vip"}]}],
			 "feature_states":[{"django_id":205,"enabled":true,"feature":{"id":105,"name":"policy_transfer_funds","type":"STANDARD"},
			 "feature_segment":{"priority":0},"feature_state_value":%s}]},
			{"id":32,"name":"standard_accounts","rules":[{"type":"ALL","conditions":[{"operator":"EQUAL","property_":"account_tier","value":"standard"}]}],
			 "feature_states":[{"django_id":206,"enabled":true,"feature":{"id":105,"name":"policy_transfer_funds","type":"STANDARD"},
			 "feature_segment":{"priority":0},"feature_state_value":%s}]},
			{"id":33,"name":"prod_env","rules":[{"type":"ALL","conditions":[{"operator":"EQUAL","property_":"env","value":"prod"}]}],
			 "feature_states":[]}
		]},
		"feature_states":[
			{"django_id":104,"enabled":%t,"feature":{"id":104,"name":"tool_transfer_funds","type":"STANDARD"},"feature_state_value":null},
			{"django_id":105,"enabled":true,"feature":{"id":105,"name":"policy_transfer_funds","type":"STANDARD"},"feature_state_value":%s},
			{"django_id":106,"enabled":true,"feature":{"id":106,"name":"agent_guardrails","type":"STANDARD"},"feature_state_value":"{\"max_actions_per_run\":%d}"},
			{"django_id":107,"enabled":true,"feature":{"id":107,"name":"tool_modify_infra","type":"STANDARD"},"feature_state_value":null},
   {"django_id":109,"enabled":true,"feature":{"id":109,"name":"policy_modify_infra","type":"STANDARD"},
    "feature_state_value":"{\"blocked_envs\":[\"  PROD \"],\"fallback_message\":\"Escalate to SRE.\"}"}
		]
	}`, version, policy(250, "Send VIP transfers to finance-ops."), policy(standardCap, "Send standard transfers to finance-ops."),
		transferEnabled, policy(500, "Send transfers to finance-ops."), actionCap))
	m.document.Store(&raw)
}

func (m *edgeMock) setAlphaSlowEnabled(t *testing.T, version string, enabled bool) {
	t.Helper()
	raw := []byte(fmt.Sprintf(`{
		"id":17,"api_key":"fixture-environment-key","updated_at":%q,
		"project":{"id":23,"organisation":{"id":1},"segments":[]},
		"feature_states":[
			{"django_id":110,"enabled":%t,"feature":{"id":110,"name":"tool_alpha_slow","type":"STANDARD"},"feature_state_value":null},
			{"django_id":106,"enabled":true,"feature":{"id":106,"name":"agent_guardrails","type":"STANDARD"},"feature_state_value":"{\"max_actions_per_run\":10}"}
		]
	}`, version, enabled))
	m.document.Store(&raw)
}

type headerTransport struct{ headers http.Header }

func (h headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for key, value := range h.headers {
		req.Header[key] = value
	}
	return http.DefaultTransport.RoundTrip(req)
}

func connectClient(t *testing.T, ctx context.Context, endpoint string, headers http.Header, changed chan struct{}, legacy ...string) *sdk.ClientSession {
	t.Helper()
	var opts sdk.ClientOptions
	if changed != nil {
		opts.ToolListChangedHandler = func(context.Context, *sdk.ToolListChangedRequest) {
			select {
			case changed <- struct{}{}:
			default:
			}
		}
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "test-client", Version: "1"}, &opts)
	transport := &sdk.StreamableClientTransport{
		Endpoint: endpoint, HTTPClient: &http.Client{Transport: headerTransport{headers: headers}}, MaxRetries: -1,
	}
	var sessionOpts *sdk.ClientSessionOptions
	if len(legacy) > 0 {
		sessionOpts = &sdk.ClientSessionOptions{ProtocolVersion: legacy[0]}
	}
	session, err := client.Connect(ctx, transport, sessionOpts)
	requireOK(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func callTool(t *testing.T, ctx context.Context, c *sdk.ClientSession, name string, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	result, err := c.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
	requireOK(t, err)
	return result
}

func hasTool(result *sdk.ListToolsResult, name string) bool {
	return slices.ContainsFunc(result.Tools, func(tool *sdk.Tool) bool { return tool.Name == name })
}

func expectBlock(t *testing.T, result *sdk.CallToolResult, decision string) map[string]any {
	t.Helper()
	body := resultObject(t, result)
	if !result.IsError || body["blocked"] != true || body["decision"] != decision {
		t.Fatalf("wanted %s, got isError=%v and %v", decision, result.IsError, body)
	}
	if len(result.Content) == 0 {
		t.Fatal("policy refusal missing text content")
	}
	text, ok := result.Content[0].(*sdk.TextContent)
	if !ok || decodeObject(t, []byte(text.Text))["decision"] != decision {
		t.Fatalf("policy refusal text = %+v", result.Content[0])
	}
	return body
}

func resultObject(t *testing.T, result *sdk.CallToolResult) map[string]any {
	t.Helper()
	object, ok := result.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("unexpected structured content %T: %+v", result.StructuredContent, result)
	}
	return object
}

func decodeObject(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var object map[string]any
	requireOK(t, json.Unmarshal(raw, &object))
	return object
}

func traceRun(t *testing.T, ctx context.Context, store *db.Store, id string) db.RunWithCalls {
	t.Helper()
	runs, err := store.ListRecentRunsWithCalls(ctx, "live", db.MaxReplayRuns)
	requireOK(t, err)
	for _, run := range runs {
		if run.RunID == id {
			return run
		}
	}
	t.Fatalf("no live run %q", id)
	return db.RunWithCalls{}
}

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestExternalUpstreamCredentialInheritanceIsolation(t *testing.T) {
	store := isolatedStore(t)
	t.Setenv("FLAGSMITH_ORG_API_KEY", "secret-org-key")
	t.Setenv("GEMINI_API_KEY", "secret-gemini-key")
	t.Setenv("BREAKER_OPERATOR_TOKENS", `[{"token":"secret","operator_id":"a","role":"author"}]`)
	t.Setenv("DATABASE_URL", "postgres://secret-user:secret-pass@127.0.0.1:5439/secret")

	mock := newEdgeMock(t)
	mock.update(t, "baseline", 500, true, 8)
	edge := flagsmith.NewEdgeClient(mock.URL, "test-server-key")
	gateway, err := NewGateway(t.Context(), config.Config{
		Upstreams: []config.UpstreamSpec{
			{
				Name:    "env-probe",
				Command: fmt.Sprintf("%q store-mcp env-probe", os.Args[0]),
				Env:     map[string]string{"UPSTREAM_EXPLICIT_TOKEN": "scoped-123"},
			},
		},
	}, store, edge, HeaderAndArgResolver{}, nil)
	requireOK(t, err)
	t.Cleanup(func() { _ = gateway.Close() })
	poller := NewPoller(gateway, 0)
	t.Cleanup(poller.Close)
	requireOK(t, poller.SyncNow(t.Context()))

	server := httptest.NewServer(gateway.HTTPHandler())
	t.Cleanup(server.Close)
	client := sdk.NewClient(&sdk.Implementation{Name: "env-probe-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(t.Context(), &sdk.StreamableClientTransport{
		Endpoint:             server.URL,
		DisableStandaloneSSE: true,
	}, nil)
	requireOK(t, err)
	t.Cleanup(func() { _ = session.Close() })

	res, err := session.CallTool(t.Context(), &sdk.CallToolParams{Name: "probe_env", Arguments: map[string]any{}})
	requireOK(t, err)
	if res.IsError {
		t.Fatalf("probe_env returned error: %+v", res)
	}
	got := resultObject(t, res)
	for _, secretKey := range []string{"FLAGSMITH_ORG_API_KEY", "GEMINI_API_KEY", "BREAKER_OPERATOR_TOKENS", "DATABASE_URL"} {
		if got[secretKey] != "" {
			t.Fatalf("external upstream inherited parent secret %s=%q", secretKey, got[secretKey])
		}
	}
	if got["UPSTREAM_EXPLICIT_TOKEN"] != "scoped-123" {
		t.Fatalf("expected explicit upstream env UPSTREAM_EXPLICIT_TOKEN=scoped-123, got %q", got["UPSTREAM_EXPLICIT_TOKEN"])
	}
}

func TestPollerSyncNowPolicyRevisionTracking(t *testing.T) {
	store := isolatedStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	makeDoc := func(updatedAt, segmentValue string, echoEnabled bool) []byte {
		return []byte(fmt.Sprintf(`{
			"id":17,"api_key":"fixture-environment-key","updated_at":%q,
			"project":{"id":23,"organisation":{"id":1},"segments":[
				{"id":31,"name":"vip_accounts","rules":[{"type":"ALL","conditions":[{"operator":"EQUAL","property_":"account_tier","value":%q}]}],
				 "feature_states":[]}
			]},
			"feature_states":[
				{"django_id":111,"enabled":%t,"feature":{"id":111,"name":"tool_echo_message","type":"STANDARD"},"feature_state_value":null}
			]
		}`, updatedAt, segmentValue, echoEnabled))
	}

	mock := newEdgeMock(t)
	initialDoc := makeDoc("2026-11-29T10:00:00Z", "vip", true)
	mock.document.Store(&initialDoc)
	edge := flagsmith.NewEdgeClient(mock.URL, "test-server-key")

	var eventMu sync.Mutex
	var syncEvents []Event
	cfg := config.Config{UpstreamCmd: strconv.Quote(os.Args[0]) + ` store-mcp "generic upstream"`}
	gateway, err := NewGateway(ctx, cfg, store, edge, HeaderAndArgResolver{}, func(event Event) {
		if event.Type != "flagsmith_sync" {
			return
		}
		eventMu.Lock()
		defer eventMu.Unlock()
		syncEvents = append(syncEvents, event)
	})
	requireOK(t, err)
	t.Cleanup(func() { requireOK(t, gateway.Close()) })

	poller := NewPoller(gateway, 0)
	t.Cleanup(poller.Close)

	syncCount := func() int {
		eventMu.Lock()
		defer eventMu.Unlock()
		return len(syncEvents)
	}

	// 1. Initial sync emits flagsmith_sync.
	requireOK(t, poller.SyncNow(ctx))
	if got := syncCount(); got != 1 {
		t.Fatalf("initial sync emitted %d flagsmith_sync events, want 1", got)
	}

	// 2. Timestamp-only CDN churn with identical policy state must NOT emit a spurious event.
	timestampOnly := makeDoc("2026-11-29T10:00:05Z", "vip", true)
	mock.document.Store(&timestampOnly)
	requireOK(t, poller.SyncNow(ctx))
	if got := syncCount(); got != 1 {
		t.Fatalf("timestamp-only update emitted spurious flagsmith_sync (%d events, want 1)", got)
	}

	// 3. Segment-rule change under the SAME timestamp (with no tool visibility change) MUST emit flagsmith_sync.
	segmentChanged := makeDoc("2026-11-29T10:00:05Z", "enterprise", true)
	mock.document.Store(&segmentChanged)
	requireOK(t, poller.SyncNow(ctx))
	if got := syncCount(); got != 2 {
		t.Fatalf("segment-rule change under same timestamp did not emit flagsmith_sync (%d events, want 2)", got)
	}

	// 4. Repeating the unchanged state emits nothing.
	requireOK(t, poller.SyncNow(ctx))
	if got := syncCount(); got != 2 {
		t.Fatalf("unchanged resync emitted spurious flagsmith_sync (%d events, want 2)", got)
	}

	// 5. Flag state change under the same timestamp also emits flagsmith_sync.
	flagChanged := makeDoc("2026-11-29T10:00:05Z", "enterprise", false)
	mock.document.Store(&flagChanged)
	requireOK(t, poller.SyncNow(ctx))
	if got := syncCount(); got != 3 {
		t.Fatalf("flag change under same timestamp did not emit flagsmith_sync (%d events, want 3)", got)
	}
}
