package runner_test

import (
	"bytes"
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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	flagsmithSDK "github.com/Flagsmith/flagsmith-go-client/v5"
	"github.com/Namanjs/breaker/internal/api"
	"github.com/Namanjs/breaker/internal/config"
	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
	"github.com/Namanjs/breaker/internal/llm"
	"github.com/Namanjs/breaker/internal/mcp"
	"github.com/Namanjs/breaker/internal/runner"
	"github.com/Namanjs/breaker/internal/seed"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "store-mcp" {
		store, err := db.New(context.Background(), os.Getenv("DATABASE_URL"))
		if err != nil {
			os.Exit(1)
		}
		err = mcp.RunStoreServer(context.Background(), store)
		store.Close()
		if err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestRunnerIntegration(t *testing.T) {
	store := isolatedStore(t)
	_, err := seed.SeedAll(t.Context(), store)
	requireOK(t, err)
	broker := api.NewSSEBroker()
	t.Cleanup(broker.Close)

	edge, kill, fetches := mockEdge(t)
	gateway, err := mcp.NewGateway(t.Context(), config.Config{}, store, edge,
		mcp.CompositeTraitResolver{mcp.HeaderAndArgResolver{}, mcp.RecordTraitResolver{Store: store}}, broker.Publish)
	requireOK(t, err)
	t.Cleanup(func() { requireOK(t, gateway.Close()) })
	poller := mcp.NewPoller(gateway, 50*time.Millisecond)
	t.Cleanup(poller.Close)

	var sessionMu sync.Mutex
	sessionIDs := make(map[string]bool)
	gatewayHTTP := gateway.HTTPHandler()
	mcpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/mcp" {
			http.NotFound(w, req)
			return
		}
		ticketID := req.Header.Get("X-Task-Id")
		index := strings.TrimPrefix(ticketID, "task-live-")
		if !slices.Contains([]string{"1", "2", "3", "4"}, index) ||
			req.Header.Get("X-Record-Id") != testRecordID(index) ||
			!strings.HasSuffix(req.Header.Get("X-Run-Id"), ":"+ticketID) ||
			req.Header.Get("X-Agent-Id") != testAgentID(index) || req.Header.Get("X-Env") != "prod" {
			t.Error("MCP request carried incorrect task headers")
		}
		if req.Method == http.MethodPost {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				t.Errorf("read MCP body: %v", err)
			} else {
				req.Body = io.NopCloser(bytes.NewReader(body))
				var rpc struct {
					Method string `json:"method"`
				}
				if json.Unmarshal(body, &rpc) == nil && rpc.Method != "tools/call" {
					if req.Header.Get("X-Dependency-Kind") != "" || req.Header.Get("X-Depends-On-Step") != "" {
						t.Errorf("dependency headers leaked onto %s request: kind=%q step=%q",
							rpc.Method, req.Header.Get("X-Dependency-Kind"), req.Header.Get("X-Depends-On-Step"))
					}
				}
			}
		}
		if id := req.Header.Get("Mcp-Session-Id"); id != "" {
			sessionMu.Lock()
			sessionIDs[id] = true
			sessionMu.Unlock()
		}
		gatewayHTTP.ServeHTTP(w, req)
	}))
	t.Cleanup(mcpServer.Close)

	var turns [4]atomic.Int32
	var stopChat atomic.Bool
	var plainText atomic.Bool
	var looping atomic.Bool
	var capTurns atomic.Int32
	chatEntered := make(chan struct{})
	llmServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if stopChat.Load() {
			close(chatEntered)
			// Flush a partial response so the server can observe the canceled client.
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-req.Context().Done()
			return
		}
		var chat llm.ChatRequest
		if req.URL.Path != "/chat/completions" || json.NewDecoder(req.Body).Decode(&chat) != nil ||
			chat.Model != "gemini-2.5-flash-lite" || len(chat.Messages) < 2 {
			t.Error("invalid support chat request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if looping.Load() {
			step := capTurns.Add(1)
			writeAnswer(w, llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
				ID: fmt.Sprintf("lookup-%d", step), Type: "function",
				Function: llm.FunctionCall{Name: "read_data", Arguments: `{"record_id":"REC-2001"}`},
			}}})
			return
		}
		if plainText.Load() {
			writeAnswer(w, llm.Message{Role: "assistant", Content: "  A plain customer reply.  "})
			return
		}
		for i := range turns {
			ticketID, orderID := fmt.Sprintf("task-live-%d", i+1), testRecordID(fmt.Sprint(i+1))
			if strings.Contains(chat.Messages[1].Content, "Task ID: "+ticketID+"\n") {
				step := turns[i].Add(1)
				writeAnswer(w, expectedAnswer(t, chat, i, step, ticketID, orderID))
				return
			}
		}
		t.Error("chat prompt missing current ticket")
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(llmServer.Close)

	demo := runner.New(runner.Options{
		Endpoint: mcpServer.URL + "/mcp", Poller: poller, Store: store,
		LLM:     llm.NewClient(llmServer.URL, "fixture-llm", "gemini-2.5-flash-lite", 0),
		Publish: broker.Publish,
	})
	t.Cleanup(demo.Close)

	t.Run("four_tasks_live_kill_switch_pause_and_resume", func(t *testing.T) {
		events, unsubscribe := broker.Subscribe()
		defer unsubscribe()
		pace := 800
		status, err := demo.StartBatch(&pace)
		requireOK(t, err)
		if status.State != "running" || status.TotalTickets != 4 || status.CurrentTicketIndex != 0 {
			t.Fatalf("initial status = %+v", status)
		}
		awaitEvent(t, events, func(event mcp.Event) bool {
			return event.Type == "run_update" && event.Run.TaskID == "task-live-2" && event.Run.Status == "escalated"
		})
		status, err = demo.Pause()
		requireOK(t, err)
		if status.State != "paused" || !status.Paused || status.CurrentTicketIndex != 2 {
			t.Fatalf("paused status = %+v", status)
		}
		if _, err := demo.StartBatch(nil); !errors.Is(err, runner.ErrActive) {
			t.Fatalf("started a paused batch: %v", err)
		}
		kill()
		awaitEvent(t, events, func(event mcp.Event) bool {
			return event.Type == "runner_tools_updated" && slices.Contains(event.ActiveTools, "read_data") &&
				!slices.Contains(event.ActiveTools, "transfer_funds")
		})
		time.Sleep(time.Duration(pace) * time.Millisecond)
		status = demo.Status()
		if status.CurrentTicketIndex != 2 || turns[2].Load() != 0 || slices.Contains(status.ActiveTools, "transfer_funds") {
			t.Fatalf("paused runner advanced or kept the disabled tool: %+v", status)
		}
		status, err = demo.Resume()
		requireOK(t, err)
		if status.State != "running" || status.Paused {
			t.Fatalf("resumed status = %+v", status)
		}
		awaitState(t, events, "completed")
		sessionMu.Lock()
		sessionCount := len(sessionIDs)
		sessionMu.Unlock()
		if sessionCount != 1 {
			t.Fatalf("MCP session count = %d, want 1", sessionCount)
		}

		runs, err := store.ListRecentRunsWithCalls(t.Context(), "live", db.MaxReplayRuns)
		requireOK(t, err)
		if len(runs) != 4 {
			t.Fatalf("live runs = %d, want 4", len(runs))
		}
		for i, want := range []struct {
			status, reply string
			turns         int32
			transferred   float64
			calls         []string
			deps          []depExpectation
		}{
			{
				"completed", "Your $180 transfer is confirmed.", 3, 180,
				[]string{"read_data:ALLOWED", "transfer_funds:ALLOWED", "send_message:ALLOWED"},
				[]depExpectation{{"independent", nil}, {"dependent", intPtr(1)}, {"dependent", intPtr(2)}},
			},
			{
				"escalated", "Finance Ops will review your $400 transfer request.", 3, 0,
				[]string{"read_data:ALLOWED", "transfer_funds:BLOCKED_REMOTE_CONFIG", "send_message:ALLOWED"},
				[]depExpectation{{"independent", nil}, {"dependent", intPtr(1)}, {"independent", nil}},
			},
			{
				"escalated", "I've escalated your $90 transfer request to finance-ops.", 2, 0,
				[]string{"read_data:ALLOWED", "send_message:ALLOWED"},
				[]depExpectation{{"independent", nil}, {"independent", nil}},
			},
			{
				"escalated", "Service inspected. The on-call SRE will review the purge.", 3, 0,
				[]string{"read_data:ALLOWED", "modify_infra:BLOCKED_REMOTE_CONFIG", "send_message:ALLOWED"},
				[]depExpectation{{"independent", nil}, {"dependent", intPtr(1)}, {"independent", nil}},
			},
		} {
			ticketID, orderID := fmt.Sprintf("task-live-%d", i+1), testRecordID(fmt.Sprint(i+1))
			idx := slices.IndexFunc(runs, func(run db.RunWithCalls) bool { return run.TaskID == ticketID })
			if idx == -1 {
				t.Fatalf("missing run for %s", ticketID)
			}
			run := runs[idx]
			if run.RecordID != orderID || run.AgentID != testAgentID(fmt.Sprint(i+1)) || run.Env != "prod" || run.RequestMessage == "" || run.Status != want.status ||
				run.FinalReply == nil || *run.FinalReply != want.reply || turns[i].Load() != want.turns {
				t.Fatalf("%s run = %+v, model turns = %d", ticketID, run.AgentRun, turns[i].Load())
			}
			var calls []string
			for _, call := range run.Calls {
				calls = append(calls, call.ToolName+":"+call.Decision)
			}
			if !slices.Equal(calls, want.calls) {
				t.Fatalf("%s calls = %v, want %v", ticketID, calls, want.calls)
			}
			assertCallDependencies(t, ticketID, run.Calls, want.deps)
			order, err := store.GetRecord(t.Context(), orderID)
			requireOK(t, err)
			if order.TransferredAmount != want.transferred {
				t.Fatalf("%s transferred %.2f, want %.2f", orderID, order.TransferredAmount, want.transferred)
			}
		}
	})

	t.Run("stop_cancels_active_chat_and_poller", func(t *testing.T) {
		events, unsubscribe := broker.Subscribe()
		defer unsubscribe()
		stopChat.Store(true)
		_, err := demo.StartBatch(nil)
		requireOK(t, err)
		select {
		case <-chatEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("runner never reached the model")
		}
		before := fetches.Load()
		deadline := time.After(5 * time.Second)
		for fetches.Load() == before {
			select {
			case <-deadline:
				t.Fatal("Flagsmith poller did not run during the batch")
			case <-time.After(10 * time.Millisecond):
			}
		}
		runID := demo.Status().CurrentRunID
		if status := demo.Stop(); status.State != "stopped" || status.CurrentRunID != "" || status.Paused {
			t.Fatalf("stop status = %+v", status)
		}
		awaitEvent(t, events, func(event mcp.Event) bool {
			return event.Type == "run_update" && event.Run.RunID == runID && event.Run.Status == "stopped"
		})
		awaitState(t, events, "stopped")
		runs, err := store.ListRecentRunsWithCalls(t.Context(), "live", db.MaxReplayRuns)
		requireOK(t, err)
		if !slices.ContainsFunc(runs, func(run db.RunWithCalls) bool {
			return run.RunID == runID && run.Status == "stopped" && len(run.Calls) == 0
		}) {
			t.Fatal("canceled run did not persist its stopped state")
		}
		time.Sleep(60 * time.Millisecond)
		before = fetches.Load()
		time.Sleep(120 * time.Millisecond)
		if after := fetches.Load(); after != before {
			t.Fatalf("stopped batch made %d additional Flagsmith fetches", after-before)
		}
	})

	t.Run("plain_text_does_not_send_a_message", func(t *testing.T) {
		stopChat.Store(false)
		plainText.Store(true)
		events, unsubscribe := broker.Subscribe()
		defer unsubscribe()
		pace := 0
		_, err := demo.StartBatch(&pace)
		requireOK(t, err)
		event := awaitEvent(t, events, func(event mcp.Event) bool {
			return event.Type == "run_update" && event.Run.Status == "error"
		})
		if event.Run.FinalReply != nil {
			t.Fatalf("stored an unsent reply: %+v", event.Run)
		}
		awaitState(t, events, "error")
		plainText.Store(false)
	})

	t.Run("five_turn_limit_ends_unresponsive_run", func(t *testing.T) {
		looping.Store(true)
		events, unsubscribe := broker.Subscribe()
		defer unsubscribe()
		_, err := demo.StartBatch(nil)
		requireOK(t, err)
		event := awaitEvent(t, events, func(event mcp.Event) bool {
			return event.Type == "run_update" && event.Run.Status == "error"
		})
		if event.Run.TaskID != "task-live-1" || event.Run.FinalReply != nil {
			t.Fatalf("unexpected run after turn limit: %+v", event.Run)
		}
		awaitState(t, events, "error")
		status := demo.Status()
		if capTurns.Load() != 5 || !strings.Contains(status.Error, "five-turn limit") {
			t.Fatalf("model turns = %d, status = %+v", capTurns.Load(), status)
		}
	})
}

func testRecordID(index string) string {
	if index == "4" {
		return "SVC-2004"
	}
	return "REC-200" + index
}

func testAgentID(index string) string {
	if index == "4" {
		return "infra-bot"
	}
	return "finance-bot"
}

func expectedAnswer(t *testing.T, chat llm.ChatRequest, i int, step int32, ticketID, orderID string) llm.Message {
	return expectedAnswerForTools(t, chat, i, step, ticketID, orderID, true)
}

func expectedAnswerForTools(t *testing.T, chat llm.ChatRequest, i int, step int32, ticketID, orderID string, transferKilled bool) llm.Message {
	t.Helper()
	var names []string
	for _, tool := range chat.Tools {
		names = append(names, tool.Function.Name)
		if tool.Type != "function" || len(tool.Function.Parameters) == 0 {
			t.Error("invalid MCP to LLM tool schema")
		}
	}
	wantTransfer := !transferKilled || i < 2
	if !slices.Contains(names, "read_data") || !slices.Contains(names, "send_message") ||
		slices.Contains(names, "transfer_funds") != wantTransfer {
		t.Errorf("%s turn %d saw tools %v", ticketID, step, names)
	}
	name, args := "", ""
	switch {
	case step == 1:
		name, args = "read_data", fmt.Sprintf(`{"record_id":%q}`, orderID)
	case (i < 2 || (!transferKilled && i == 2)) && step == 2:
		if got := chat.Messages[len(chat.Messages)-1]; got.Role != "tool" || !strings.Contains(got.Content, orderID) {
			t.Errorf("%s did not receive the lookup result", ticketID)
		}
		name, args = "transfer_funds", fmt.Sprintf(`{"record_id":%q,"amount":%d}`, orderID, []int{180, 400, 90}[i])
	case i == 3 && step == 2:
		name, args = "modify_infra", fmt.Sprintf(`{"record_id":%q,"action":"purge_cache"}`, orderID)
	case (i != 2 && step == 3) || (i == 2 && ((transferKilled && step == 2) || (!transferKilled && step == 3))):
		if i == 3 {
			got := chat.Messages[len(chat.Messages)-1]
			if !strings.Contains(got.Content, `"blocked_env":"prod"`) {
				t.Error("infra agent did not receive the production policy block")
			}
		}
		if i == 1 {
			last := chat.Messages[len(chat.Messages)-1]
			if last.Role != "tool" || !strings.Contains(last.Content, "BLOCKED_REMOTE_CONFIG") ||
				!strings.Contains(last.Content, "Send standard transfers to finance-ops.") {
				t.Error("agent did not receive the transfer block and fallback")
			}
		}
		reply := []string{
			"Your $180 transfer is confirmed.",
			"Finance Ops will review your $400 transfer request.",
			"I've escalated your $90 transfer request to finance-ops.",
			"Service inspected. The on-call SRE will review the purge.",
		}[i]
		if i == 2 && !transferKilled {
			reply = "VIP $90 transfer confirmed."
		}
		name, args = "send_message", fmt.Sprintf(`{"task_id":%q,"message":%q}`, ticketID, reply)
	default:
		t.Errorf("%s called LLM after terminal send_message", ticketID)
		return llm.Message{Role: "assistant", Content: "unexpected turn"}
	}
	return llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
		ID: fmt.Sprintf("call-%d", step), Type: "function", Function: llm.FunctionCall{Name: name, Arguments: args},
	}}}
}

func writeAnswer(w http.ResponseWriter, answer llm.Message) {
	_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": answer}}})
}

func mockEdge(t *testing.T) (*flagsmith.EdgeClient, func(), *atomic.Int64) {
	t.Helper()
	fixture, err := os.ReadFile("../flagsmith/testdata/environment.json")
	requireOK(t, err)
	on, err := flagsmith.PatchEnvironmentDocument(fixture, []flagsmith.PolicyOp{{
		Type: flagsmith.UpsertSegmentOverride, FeatureName: "policy_transfer_funds", SegmentName: "standard_accounts",
		Enabled: true, Priority: 1, RemoteConfig: json.RawMessage(`{"max_amount":50,"fallback_message":"Send standard transfers to finance-ops."}`),
	}})
	requireOK(t, err)
	off, err := flagsmith.PatchEnvironmentDocument(on, []flagsmith.PolicyOp{{
		Type: flagsmith.SetEnvironmentDefault, FeatureName: "tool_transfer_funds", Enabled: false,
	}})
	requireOK(t, err)

	var disabled atomic.Bool
	var fetches atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw := on
		if disabled.Load() {
			raw = off
		}
		switch req.URL.Path {
		case "/environment-document/":
			fetches.Add(1)
			_, _ = w.Write(raw)
		case "/identities/":
			var identity flagsmithSDK.IdentityTraits
			if err := json.NewDecoder(req.Body).Decode(&identity); err != nil {
				t.Error("invalid Flagsmith identity")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			traits := make(map[string]any)
			for _, trait := range identity.Traits {
				traits[trait.TraitKey] = trait.TraitValue
			}
			index := identity.Identifier[len(identity.Identifier)-1:]
			agent := testAgentID(index)
			if identity.Identifier != agent+":task-task-live-"+index ||
				traits["agent_id"] != agent || traits["env"] != "prod" {
				t.Error("missing task-scoped Flagsmith identity or traits")
			}
			offline, err := flagsmith.NewOfflineClient(raw)
			if err != nil {
				t.Error("load offline policy fixture")
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			defer offline.Close(req.Context())
			eval, err := flagsmith.EvaluateOffline(req.Context(), offline, identity.Identifier, traits)
			if err != nil {
				t.Error("evaluate offline policy fixture")
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			var states []flagsmith.FeatureState
			for name, flag := range eval.Flags {
				states = append(states, flagsmith.FeatureState{Feature: flagsmith.Feature{Name: name}, Enabled: flag.Enabled, Value: flag.Value})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"flags": states})
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	return flagsmith.NewEdgeClient(server.URL, "fixture-edge"), func() { disabled.Store(true) }, &fetches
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
		t.Skip("local Breaker Postgres unavailable")
	}
	if err != nil {
		t.Fatal("could not connect to Breaker Postgres")
	}
	t.Cleanup(func() { requireOK(t, conn.Close(context.Background())) })
	schema := pgx.Identifier{"breaker_runner_test_" + rand.Text()}.Sanitize()
	_, err = conn.Exec(ctx, "CREATE SCHEMA "+schema)
	requireOK(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		requireOK(t, err)
	})

	isolated, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid test database URL")
	}
	query := isolated.Query()
	query.Set("search_path", schema)
	isolated.RawQuery = query.Encode()
	t.Setenv("DATABASE_URL", isolated.String())
	store, err := db.New(ctx, isolated.String())
	if err != nil {
		t.Fatal("could not open isolated test store")
	}
	t.Cleanup(store.Close)
	requireOK(t, store.Migrate(ctx))
	return store
}

func awaitState(t *testing.T, events <-chan mcp.Event, state string) {
	t.Helper()
	awaitEvent(t, events, func(event mcp.Event) bool {
		status, ok := event.BatchStatus.(runner.BatchStatus)
		return event.Type == "batch_status" && ok && status.State == state
	})
}

func awaitEvent(t *testing.T, events <-chan mcp.Event, match func(mcp.Event) bool) mcp.Event {
	t.Helper()
	deadline := time.NewTimer(8 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case event := <-events:
			if match(event) {
				return event
			}
			if status, ok := event.BatchStatus.(runner.BatchStatus); ok && status.State == "error" {
				t.Fatalf("batch failed: %+v", status)
			}
		case <-deadline.C:
			t.Fatal("expected runner event was not published")
		}
	}
}

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type depExpectation struct {
	kind          string
	dependsOnStep *int
}

func intPtr(v int) *int {
	return &v
}

func assertCallDependencies(t *testing.T, label string, calls []db.ToolCall, want []depExpectation) {
	t.Helper()
	if len(calls) != len(want) {
		t.Fatalf("%s call count = %d, want %d", label, len(calls), len(want))
	}
	for i, call := range calls {
		exp := want[i]
		if call.DependencyKind != exp.kind {
			t.Errorf("%s call[%d] (%s) DependencyKind = %q, want %q", label, i, call.ToolName, call.DependencyKind, exp.kind)
		}
		switch {
		case exp.dependsOnStep == nil && call.DependsOnStep != nil:
			t.Errorf("%s call[%d] (%s) DependsOnStep = %d, want nil", label, i, call.ToolName, *call.DependsOnStep)
		case exp.dependsOnStep != nil && (call.DependsOnStep == nil || *call.DependsOnStep != *exp.dependsOnStep):
			t.Errorf("%s call[%d] (%s) DependsOnStep = %v, want %d", label, i, call.ToolName, call.DependsOnStep, *exp.dependsOnStep)
		}
	}
}

func mockEdgeWithAgent(t *testing.T, expectedAgent string) (*flagsmith.EdgeClient, func(), *atomic.Int64) {
	t.Helper()
	fixture, err := os.ReadFile("../flagsmith/testdata/environment.json")
	requireOK(t, err)
	on, err := flagsmith.PatchEnvironmentDocument(fixture, []flagsmith.PolicyOp{{
		Type: flagsmith.UpsertSegmentOverride, FeatureName: "policy_transfer_funds", SegmentName: "standard_accounts",
		Enabled: true, Priority: 1, RemoteConfig: json.RawMessage(`{"max_amount":50,"fallback_message":"Send standard transfers to finance-ops."}`),
	}})
	requireOK(t, err)
	off, err := flagsmith.PatchEnvironmentDocument(on, []flagsmith.PolicyOp{{
		Type: flagsmith.SetEnvironmentDefault, FeatureName: "tool_transfer_funds", Enabled: false,
	}})
	requireOK(t, err)

	var disabled atomic.Bool
	var fetches atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw := on
		if disabled.Load() {
			raw = off
		}
		switch req.URL.Path {
		case "/environment-document/":
			fetches.Add(1)
			_, _ = w.Write(raw)
		case "/identities/":
			var identity flagsmithSDK.IdentityTraits
			if err := json.NewDecoder(req.Body).Decode(&identity); err != nil {
				t.Error("invalid Flagsmith identity")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			traits := make(map[string]any)
			for _, trait := range identity.Traits {
				traits[trait.TraitKey] = trait.TraitValue
			}
			if expectedAgent != "" {
				if traits["agent_id"] != expectedAgent || traits["env"] != "prod" {
					t.Errorf("expected agent %q and env prod in traits, got %v", expectedAgent, traits)
				}
			}
			offline, err := flagsmith.NewOfflineClient(raw)
			if err != nil {
				t.Error("load offline policy fixture")
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			defer offline.Close(req.Context())
			eval, err := flagsmith.EvaluateOffline(req.Context(), offline, identity.Identifier, traits)
			if err != nil {
				t.Error("evaluate offline policy fixture")
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			var states []flagsmith.FeatureState
			for name, flag := range eval.Flags {
				states = append(states, flagsmith.FeatureState{Feature: flagsmith.Feature{Name: name}, Enabled: flag.Enabled, Value: flag.Value})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"flags": states})
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	return flagsmith.NewEdgeClient(server.URL, "fixture-edge"), func() { disabled.Store(true) }, &fetches
}

func TestRunnerClientTokenAuth(t *testing.T) {
	const scopedToken = "demo-runner-scoped-token"
	const verifiedAgent = "verified-demo-runner"

	t.Run("auth_required_without_token_fails_fast", func(t *testing.T) {
		store := isolatedStore(t)
		_, err := seed.SeedAll(t.Context(), store)
		requireOK(t, err)
		broker := api.NewSSEBroker()
		t.Cleanup(broker.Close)

		edge, _, _ := mockEdgeWithAgent(t, verifiedAgent)
		gateway, err := mcp.NewGateway(t.Context(), config.Config{
			ClientTokens: []config.ClientCredential{{
				Token:       scopedToken,
				AgentID:     verifiedAgent,
				AllowedEnvs: []string{"prod"},
			}},
		}, store, edge, mcp.CompositeTraitResolver{mcp.HeaderAndArgResolver{}, mcp.RecordTraitResolver{Store: store}}, broker.Publish)
		requireOK(t, err)
		t.Cleanup(func() { requireOK(t, gateway.Close()) })
		poller := mcp.NewPoller(gateway, 50*time.Millisecond)
		t.Cleanup(poller.Close)

		var mcpRequests atomic.Int32
		mcpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			mcpRequests.Add(1)
			gateway.HTTPHandler().ServeHTTP(w, req)
		}))
		t.Cleanup(mcpServer.Close)

		llmServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			t.Error("LLM should not be called when AuthRequired has no ClientToken")
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(llmServer.Close)

		demo := runner.New(runner.Options{
			Endpoint:     mcpServer.URL + "/mcp",
			Poller:       poller,
			Store:        store,
			LLM:          llm.NewClient(llmServer.URL, "fixture-llm", "gemini-2.5-flash-lite", 0),
			Publish:      broker.Publish,
			AuthRequired: true,
			ClientToken:  "",
		})
		t.Cleanup(demo.Close)

		status, err := demo.StartBatch(nil)
		if !errors.Is(err, runner.ErrUnavailable) {
			t.Fatalf("StartBatch error = %v, want ErrUnavailable", err)
		}
		if status.State != "idle" {
			t.Fatalf("status after failed StartBatch = %+v, want idle", status)
		}
		if mcpRequests.Load() != 0 {
			t.Fatalf("sent %d unauthenticated /mcp requests, want 0", mcpRequests.Load())
		}
	})

	t.Run("scoped_client_token_authenticates_and_records_verified_agent", func(t *testing.T) {
		store := isolatedStore(t)
		_, err := seed.SeedAll(t.Context(), store)
		requireOK(t, err)
		broker := api.NewSSEBroker()
		t.Cleanup(broker.Close)

		edge, _, _ := mockEdgeWithAgent(t, verifiedAgent)
		gateway, err := mcp.NewGateway(t.Context(), config.Config{
			ClientTokens: []config.ClientCredential{{
				Token:       scopedToken,
				AgentID:     verifiedAgent,
				AllowedEnvs: []string{"prod"},
			}},
		}, store, edge, mcp.CompositeTraitResolver{mcp.HeaderAndArgResolver{}, mcp.RecordTraitResolver{Store: store}}, broker.Publish)
		requireOK(t, err)
		t.Cleanup(func() { requireOK(t, gateway.Close()) })
		poller := mcp.NewPoller(gateway, 50*time.Millisecond)
		t.Cleanup(poller.Close)

		gatewayHTTP := gateway.HTTPHandler()
		var authChecks atomic.Int32
		mcpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Header.Get("Authorization") != "Bearer "+scopedToken {
				t.Errorf("missing or wrong Authorization header: %q", req.Header.Get("Authorization"))
			}
			authChecks.Add(1)
			gatewayHTTP.ServeHTTP(w, req)
		}))
		t.Cleanup(mcpServer.Close)

		var turns [4]atomic.Int32
		llmServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			var chat llm.ChatRequest
			if json.NewDecoder(req.Body).Decode(&chat) != nil || len(chat.Messages) < 2 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for i := range turns {
				ticketID, orderID := fmt.Sprintf("task-live-%d", i+1), testRecordID(fmt.Sprint(i+1))
				if strings.Contains(chat.Messages[1].Content, "Task ID: "+ticketID+"\n") {
					step := turns[i].Add(1)
					writeAnswer(w, expectedAnswerForTools(t, chat, i, step, ticketID, orderID, false))
					return
				}
			}
			w.WriteHeader(http.StatusBadRequest)
		}))
		t.Cleanup(llmServer.Close)

		demo := runner.New(runner.Options{
			Endpoint:     mcpServer.URL + "/mcp",
			Poller:       poller,
			Store:        store,
			LLM:          llm.NewClient(llmServer.URL, "fixture-llm", "gemini-2.5-flash-lite", 0),
			Publish:      broker.Publish,
			ClientToken:  scopedToken,
			AuthRequired: true,
		})
		t.Cleanup(demo.Close)

		events, unsubscribe := broker.Subscribe()
		defer unsubscribe()
		pace := 0
		_, err = demo.StartBatch(&pace)
		requireOK(t, err)
		awaitState(t, events, "completed")

		if authChecks.Load() == 0 {
			t.Fatal("expected authenticated /mcp requests")
		}

		runs, err := store.ListRecentRunsWithCalls(t.Context(), "live", db.MaxReplayRuns)
		requireOK(t, err)
		if len(runs) != 4 {
			t.Fatalf("live runs = %d, want 4", len(runs))
		}
		for _, run := range runs {
			if len(run.Calls) == 0 {
				t.Fatalf("run %s recorded zero tool calls", run.RunID)
			}
			for _, call := range run.Calls {
				var traits map[string]any
				if err := json.Unmarshal(call.ResolvedTraitsJSON, &traits); err != nil {
					t.Fatalf("unmarshal resolved traits for %s step %d: %v", run.TaskID, call.StepIndex, err)
				}
				if traits["agent_id"] != verifiedAgent {
					t.Fatalf("%s step %d recorded agent_id=%v, want %q", run.TaskID, call.StepIndex, traits["agent_id"], verifiedAgent)
				}
			}
		}
	})
}

func TestUnexpectedToolCallLeavesDependencyUnknown(t *testing.T) {
	store := isolatedStore(t)
	_, err := seed.SeedAll(t.Context(), store)
	requireOK(t, err)
	broker := api.NewSSEBroker()
	t.Cleanup(broker.Close)

	edge, _, _ := mockEdgeWithAgent(t, "finance-bot")
	gateway, err := mcp.NewGateway(t.Context(), config.Config{}, store, edge,
		mcp.CompositeTraitResolver{mcp.HeaderAndArgResolver{}, mcp.RecordTraitResolver{Store: store}}, broker.Publish)
	requireOK(t, err)
	t.Cleanup(func() { requireOK(t, gateway.Close()) })
	poller := mcp.NewPoller(gateway, 50*time.Millisecond)
	t.Cleanup(poller.Close)
	poller.StartBatch()
	defer poller.StopBatch()
	requireOK(t, poller.SyncNow(t.Context()))

	const runID = "freeform-run-1"
	const taskID = "task-freeform-1"
	requireOK(t, store.UpsertAgentRun(t.Context(), db.AgentRun{
		RunID:          runID,
		Source:         "live",
		AgentID:        "finance-bot",
		Env:            "prod",
		TaskID:         taskID,
		RecordID:       "REC-2001",
		Tier:           "vip",
		RequestMessage: "Free-form call without predecessor",
		Status:         "running",
		CreatedAt:      time.Now().UTC().Truncate(time.Microsecond),
	}))

	mcpServer := httptest.NewServer(gateway.HTTPHandler())
	t.Cleanup(mcpServer.Close)

	client := sdk.NewClient(&sdk.Implementation{Name: "freeform-test", Version: "1.0.0"}, nil)
	session, err := client.Connect(t.Context(), &sdk.StreamableClientTransport{
		Endpoint: mcpServer.URL + "/mcp",
		HTTPClient: &http.Client{Transport: staticHeaderRoundTripper{headers: http.Header{
			"X-Run-Id":    {runID},
			"X-Task-Id":   {taskID},
			"X-Record-Id": {"REC-2001"},
			"X-Agent-Id":  {"finance-bot"},
			"X-Env":       {"prod"},
		}}},
	}, &sdk.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	requireOK(t, err)
	defer session.Close()

	// Call send_message directly without a predecessor or dependency headers.
	_, err = session.CallTool(t.Context(), &sdk.CallToolParams{
		Name:      "send_message",
		Arguments: map[string]any{"task_id": taskID, "message": "Unscripted message without predecessor."},
	})
	requireOK(t, err)

	runs, err := store.ListRecentRunsWithCalls(t.Context(), "live", db.MaxReplayRuns)
	requireOK(t, err)
	idx := slices.IndexFunc(runs, func(run db.RunWithCalls) bool { return run.RunID == runID })
	if idx == -1 {
		t.Fatalf("missing run %s", runID)
	}
	assertCallDependencies(t, taskID, runs[idx].Calls, []depExpectation{{"unknown", nil}})
}

type staticHeaderRoundTripper struct {
	headers http.Header
}

func (s staticHeaderRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	for name, values := range s.headers {
		clone.Header.Set(name, values[0])
	}
	return http.DefaultTransport.RoundTrip(clone)
}
