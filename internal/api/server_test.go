package api

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Namanjs/breaker/internal/copilot"
	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
	"github.com/Namanjs/breaker/internal/llm"
	"github.com/Namanjs/breaker/internal/mcp"
	"github.com/Namanjs/breaker/internal/runner"
	"github.com/Namanjs/breaker/internal/seed"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const capOps = `[{"type":"upsert_segment_override","feature_name":"policy_transfer_funds","segment_name":"standard_accounts","priority":1,"enabled":true,"remote_config":{"max_amount":50,"fallback_message":"Escalate to finance-ops for human approval."}}]`
const killOps = `[{"type":"set_environment_default","feature_name":"tool_transfer_funds","enabled":false}]`

func TestEmbeddedConsole(t *testing.T) {
	broker := NewSSEBroker()
	defer broker.Close()
	handler := (&Server{
		Broker: broker,
		Gateway: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusAccepted)
		}),
	}).Handler()

	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}

	root := get("/")
	body := root.Body.String()
	switch root.Code {
	case http.StatusOK:
		if !strings.Contains(body, "Breaker — Console") || !strings.HasPrefix(root.Header().Get("Content-Type"), "text/html") {
			t.Fatal("expected the embedded console HTML")
		}
		assets := regexp.MustCompile(`(?:src|href)="(/assets/[^"]+)"`).FindAllStringSubmatch(body, -1)
		if len(assets) < 2 {
			t.Fatal("expected bundled JS and CSS in the console HTML")
		}
		for _, match := range assets {
			rec := get(match[1])
			if rec.Code != http.StatusOK || rec.Body.Len() == 0 || strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
				t.Fatalf("embedded asset %s returned %d (%s)", match[1], rec.Code, rec.Header().Get("Content-Type"))
			}
		}
	case http.StatusServiceUnavailable:
		if !strings.HasPrefix(root.Header().Get("Content-Type"), "text/plain") ||
			!strings.Contains(body, "npm --prefix web run build") {
			t.Fatal("expected a plain-text frontend build command")
		}
	default:
		t.Fatalf("console returned %d", root.Code)
	}

	if rec := get("/console/example"); rec.Code != root.Code || rec.Body.String() != body {
		t.Fatal("expected browser routes to use the console fallback")
	}
	if rec := get("/assets/missing.js"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing asset returned %d", rec.Code)
	}
	for _, path := range []string{"/api", "/api/does-not-exist"} {
		var result map[string]string
		rec := get(path)
		if rec.Code != http.StatusNotFound || rec.Header().Get("Content-Type") != "application/json" ||
			json.Unmarshal(rec.Body.Bytes(), &result) != nil || result["error"] == "" {
			t.Fatalf("%s returned %d (%s)", path, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	if rec := get("/api/demo/reset"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("known API route with unsupported method returned %d", rec.Code)
	}
	if rec := get("/mcp"); rec.Code != http.StatusAccepted {
		t.Fatalf("MCP route returned %d", rec.Code)
	}
	if rec := get("/mcp/missing"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown MCP path returned %d", rec.Code)
	}
}

func TestConsoleAPI(t *testing.T) {
	store := isolatedStore(t)
	_, err := seed.SeedAll(t.Context(), store)
	requireOK(t, err)
	edgeURL := mockFlagsmith(t)
	edge := flagsmith.NewEdgeClient(edgeURL, "fixture-server")
	llmServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proposal := `{"summary":"Cap standard transfers","rationale":"Escalate larger transfers","ops":` + capOps + `}`
		writeJSON(w, http.StatusOK, map[string]any{"choices": []map[string]any{{"message": llm.Message{Role: "assistant", Content: proposal}}}})
	}))
	defer llmServer.Close()
	broker := NewSSEBroker()
	defer broker.Close()
	var syncs atomic.Int32
	server := &Server{
		Store: store, Edge: edge, Management: flagsmith.NewManagementClient(edgeURL, "fixture-org", edge),
		Assistant: copilot.NewRuleAssistant(llm.NewClient(llmServer.URL, "fixture-token", "", 0)),
		Broker:    broker, Gateway: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) }),
		Poller: syncFunc(func(context.Context) error { syncs.Add(1); return nil }),
	}
	handler := server.Handler()
	t.Run("read_routes_and_cors", func(t *testing.T) {
		request(t, handler, "POST", "/mcp", "", 202, nil)
		var health map[string]string
		request(t, handler, "GET", "/healthz", "", 200, &health)
		if health["status"] != "ok" {
			t.Fatal(health)
		}
		var records, alias []db.OpsRecord
		request(t, handler, "GET", "/api/records", "", 200, &records)
		request(t, handler, "GET", "/api/orders", "", 200, &alias)
		if len(records) != 10 || !slices.Equal(records, alias) {
			t.Fatalf("records endpoint returned %d records, alias returned %d", len(records), len(alias))
		}
		var runs []db.RunWithCalls
		request(t, handler, "GET", "/api/traces?source=seeded", "", 200, &runs)
		if len(runs) != 6 || runs[0].Source != "seeded" || len(runs[0].Calls) == 0 {
			t.Fatal("expected seeded traces with calls")
		}
		var environment flagsmith.EnvironmentSummary
		request(t, handler, "GET", "/api/flagsmith/state", "", 200, &environment)
		if !environment.Flags["tool_transfer_funds"].Enabled {
			t.Fatal("expected live Flagsmith flag")
		}
		for _, origin := range []string{"http://localhost:5173", "http://127.0.0.1:5173", "https://foreign.example"} {
			req := httptest.NewRequest("OPTIONS", "/api/demo/reset", nil)
			req.Header.Set("Origin", origin)
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if strings.HasPrefix(origin, "http://") {
				if res.Code != 204 || res.Header().Get("Access-Control-Allow-Origin") != origin {
					t.Fatalf("unexpected preflight response for %s", origin)
				}
			} else if res.Code != 403 {
				t.Fatal("foreign console request accepted")
			}
		}
	})
	t.Run("dry_run_and_draft", func(t *testing.T) {
		assertCap := func(report *flagsmith.DryRunReport) {
			t.Helper()
			if report == nil || report.BlockedCount != 2 || report.CancelledFollowupsCount != 2 || report.PreservedCount != 11 {
				t.Fatalf("unexpected dry-run: %+v", report)
			}
		}
		var report flagsmith.DryRunReport
		request(t, handler, "POST", "/api/dry-run", `{"ops":`+capOps+`}`, 200, &report)
		assertCap(&report)
		request(t, handler, "POST", "/api/dry-run", `{"ops":[]}`, 400, nil)

		var draft copilot.DraftResult
		request(t, handler, "POST", "/api/assistant/draft", `{"prompt":"Cap standard transfers at $50"}`, 200, &draft)
		assertCap(draft.DryRun)
		if draft.EnvironmentSummary == nil || draft.Proposal.Ops[0].FeatureName != "policy_transfer_funds" {
			t.Fatal("missing draft environment or proposal")
		}
		for _, bad := range []string{`{}`, `{"incident_call_id":-1}`, `{"incident_call_id":9999999}`, `{"prompt":"cap"}{}`} {
			request(t, handler, "POST", "/api/assistant/draft", bad, 400, nil)
		}
	})
	t.Run("apply_persist_and_revert", func(t *testing.T) {
		events, unsubscribe := broker.Subscribe()
		defer unsubscribe()
		var applied struct {
			Deployment db.PolicyDeployment    `json:"deployment"`
			Result     flagsmith.ApplyResult  `json:"apply_result"`
			DryRun     flagsmith.DryRunReport `json:"dry_run"`
		}
		const body = `{"prompt":"Stop transfers","summary":"Disable transfers","rationale":"Emergency pause","ops":` + killOps + `}`
		request(t, handler, "POST", "/api/policies/apply", body, 200, &applied)
		id := applied.Deployment.ID
		stored, err := store.GetPolicyDeployment(t.Context(), id)
		requireOK(t, err)
		var before []flagsmith.PolicyOp
		requireOK(t, json.Unmarshal(stored.BeforeSnapshotJSON, &before))
		var report flagsmith.DryRunReport
		requireOK(t, json.Unmarshal(stored.WhatIfSummaryJSON, &report))
		if stored.Status != "applied" || stored.Prompt != "Stop transfers" || len(before) != 1 || !before[0].Enabled ||
			report.BlockedCount != 4 || applied.DryRun.BlockedCount != report.BlockedCount || !applied.Result.Synced ||
			applied.Result.Summary.Flags["tool_transfer_funds"].Enabled {
			t.Fatal("expected persisted snapshot and simulation, with transfer disabled")
		}
		assertEvent(t, events, "policy_applied", id)
		var deployments []db.PolicyDeployment
		request(t, handler, "GET", "/api/deployments", "", 200, &deployments)
		if len(deployments) != 1 || deployments[0].ID != id {
			t.Fatal("expected the persisted deployment")
		}

		path := fmt.Sprintf("/api/policies/%d/revert", id)
		var reverted struct {
			Deployment db.PolicyDeployment   `json:"deployment"`
			Result     flagsmith.ApplyResult `json:"revert_result"`
		}
		request(t, handler, "POST", path, "", 200, &reverted)
		stored, err = store.GetPolicyDeployment(t.Context(), id)
		requireOK(t, err)
		if stored.Status != "rolled_back" || stored.RolledBackAt == nil || reverted.Deployment.Status != stored.Status ||
			!reverted.Result.Synced || !reverted.Result.Summary.Flags["tool_transfer_funds"].Enabled {
			t.Fatal("expected rollback persisted and transfer restored")
		}
		assertEvent(t, events, "policy_reverted", id)
		request(t, handler, "POST", path, "", 409, nil)
		request(t, handler, "POST", "/api/policies/9999999/revert", "", 404, nil)
		if syncs.Load() != 2 {
			t.Fatalf("got %d policy syncs", syncs.Load())
		}
	})
	t.Run("demo_reset", func(t *testing.T) {
		events, unsubscribe := broker.Subscribe()
		defer unsubscribe()
		_, err := store.ApplyTransfer(t.Context(), "REC-1001", 15)
		requireOK(t, err)
		requireOK(t, store.UpsertAgentRun(t.Context(), db.AgentRun{RunID: "reset-me", Source: "live", Status: "completed"}))
		poller := &blockingBatchPoller{}
		server.Runner = runner.New(runner.Options{LLM: llm.NewClient("", "fixture-support", "", 0), Poller: poller})
		t.Cleanup(server.Runner.Close)
		request(t, handler, "POST", "/api/demo/run-batch", "", 202, nil)
		var reset struct {
			Database  seed.Counts                   `json:"database"`
			Flagsmith *flagsmith.EnvironmentSummary `json:"flagsmith"`
		}
		request(t, handler, "POST", "/api/demo/reset", "", 200, &reset)
		order, err := store.GetRecord(t.Context(), "REC-1001")
		requireOK(t, err)
		runs, err := store.ListRunsWithCalls(t.Context(), "live")
		requireOK(t, err)
		if reset.Database.ToolCalls != 15 || order.TransferredAmount != 0 || len(runs) != 0 || reset.Flagsmith != nil {
			t.Fatal("database reset did not restore demo data")
		}
		var deployments []db.PolicyDeployment
		request(t, handler, "GET", "/api/deployments", "", 200, &deployments)
		if deployments == nil || len(deployments) != 0 {
			t.Fatalf("expected empty deployments array, got %+v", deployments)
		}
		assertEvent(t, events, "demo_reset", 0)
		if server.Runner.Status().State != "stopped" || poller.active.Load() != 0 {
			t.Fatal("reset returned with a demo batch still running")
		}
		_, err = server.Management.ApplyOps(t.Context(), []flagsmith.PolicyOp{
			{Type: flagsmith.SetEnvironmentDefault, FeatureName: "tool_transfer_funds"},
		})
		requireOK(t, err)
		request(t, handler, "POST", "/api/demo/reset", `{"reset_flagsmith":true}`, 200, &reset)
		if reset.Flagsmith == nil || !reset.Flagsmith.Flags["tool_transfer_funds"].Enabled || syncs.Load() != 3 {
			t.Fatal("Flagsmith reset did not return or sync the environment")
		}
		assertEvent(t, events, "demo_reset", 0)
	})
}

func TestConsoleMissingKeys(t *testing.T) {
	broker := NewSSEBroker()
	defer broker.Close()
	handler := (&Server{Gateway: http.NotFoundHandler(), Broker: broker}).Handler()
	for _, tc := range []struct{ path, body, setting string }{
		{"/api/assistant/draft", `{"prompt":"Cap transfers"}`, "COPILOT_LLM_API_KEY"},
		{"/api/policies/apply", `{"ops":` + killOps + `}`, "FLAGSMITH_ORG_API_KEY"},
		{"/api/policies/1/revert", "", "FLAGSMITH_ORG_API_KEY"},
		{"/api/demo/reset", `{"reset_flagsmith":true}`, "FLAGSMITH_ORG_API_KEY"},
		{"/api/demo/run-batch", "", "SUPPORT_LLM_API_KEY"},
	} {
		var response map[string]string
		request(t, handler, "POST", tc.path, tc.body, 503, &response)
		if !strings.Contains(response["error"], tc.setting) {
			t.Fatalf("missing setting name in %s response", tc.path)
		}
	}
}

func TestDemoBatchControls(t *testing.T) {
	broker := NewSSEBroker()
	t.Cleanup(broker.Close)
	poller := &blockingBatchPoller{}
	demo := runner.New(runner.Options{
		LLM: llm.NewClient("", "fixture-support", "", 0), Poller: poller, Publish: broker.Publish,
	})
	t.Cleanup(demo.Close)
	handler := (&Server{Broker: broker, Gateway: http.NotFoundHandler(), Runner: demo}).Handler()
	events, unsubscribe := broker.Subscribe()
	defer unsubscribe()

	check := func(method, path, body string, statusCode int, state string) {
		t.Helper()
		var status runner.BatchStatus
		request(t, handler, method, "/api/demo/"+path, body, statusCode, &status)
		if status.State != state || status.Paused != (state == "paused") || status.TotalTickets != 4 ||
			status.CurrentTicketIndex != 0 || status.CurrentRunID != "" || status.ActiveTools == nil {
			t.Fatalf("%s status = %+v", path, status)
		}
	}
	check("GET", "status", "", 200, "idle")
	request(t, handler, "POST", "/api/demo/pause", "", 409, nil)
	request(t, handler, "POST", "/api/demo/resume", "", 409, nil)
	for _, body := range []string{`{"pace_ms":-1}`, `{"pace_ms":0.25}`, `{"pace_ms":9223372036854775807}`, `{"pace":5}`, `{}{}`} {
		request(t, handler, "POST", "/api/demo/run-batch", body, 400, nil)
	}
	check("POST", "run-batch", `{"pace_ms":0}`, 202, "running")
	request(t, handler, "POST", "/api/demo/run-batch", "", 409, nil)
	check("POST", "pause", "", 200, "paused")
	check("GET", "status", "", 200, "paused")
	request(t, handler, "POST", "/api/demo/pause", "", 409, nil)
	request(t, handler, "POST", "/api/demo/run-batch", "", 409, nil)
	check("POST", "resume", "", 200, "running")
	request(t, handler, "POST", "/api/demo/resume", "", 409, nil)
	check("POST", "stop", "", 200, "stopped")
	check("GET", "status", "", 200, "stopped")
	check("POST", "stop", "", 200, "stopped")
	if poller.active.Load() != 0 {
		t.Fatal("stopped batch retained its poller")
	}

	for _, want := range []string{"running", "paused", "running", "stopped"} {
		select {
		case event := <-events:
			if status, ok := event.BatchStatus.(runner.BatchStatus); event.Type != "batch_status" || !ok || status.State != want {
				t.Fatalf("got %+v, want %s batch_status", event, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("missing %s batch_status", want)
		}
	}
	check("POST", "run-batch", "", 202, "running")
	check("POST", "stop", "", 200, "stopped")
}

type blockingBatchPoller struct {
	active atomic.Int32
}

func (p *blockingBatchPoller) StartBatch() { p.active.Add(1) }
func (p *blockingBatchPoller) StopBatch()  { p.active.Add(-1) }

func (*blockingBatchPoller) SyncNow(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestConsoleSSE(t *testing.T) {
	broker := NewSSEBroker()
	server := httptest.NewServer((&Server{Broker: broker, Gateway: http.NotFoundHandler()}).Handler())
	defer server.Close()
	defer broker.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", server.URL+"/api/events", nil)
	requireOK(t, err)
	response, err := server.Client().Do(req)
	requireOK(t, err)
	defer response.Body.Close()
	if response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatal("missing event-stream content type")
	}
	scanner := bufio.NewScanner(response.Body)
	if !scanner.Scan() || scanner.Text() != ": connected" || !scanner.Scan() || scanner.Text() != "" {
		t.Fatal("expected initial SSE frame before publishing")
	}
	for _, event := range []mcp.Event{
		{Type: "tool_call", ToolCall: &db.ToolCall{ID: 12}},
		{Type: "flagsmith_sync", UpdatedAt: "fixture"},
		{Type: "tools_list_changed", VisibilityChanges: []mcp.ToolVisibilityChange{{ToolName: "transfer_funds"}}},
		{Type: "batch_status", BatchStatus: runner.IdleStatus()},
		{Type: "run_update", Run: &db.AgentRun{RunID: "fixture-run", Status: "running"}},
		{Type: "runner_tools_updated", ActiveTools: []string{"read_data", "send_message"}},
	} {
		broker.Publish(event)
		if !scanner.Scan() || scanner.Text() != "event: "+event.Type || !scanner.Scan() {
			t.Fatalf("missing SSE frame for %s", event.Type)
		}
		data, ok := strings.CutPrefix(scanner.Text(), "data: ")
		expected, err := json.Marshal(event)
		requireOK(t, err)
		if !ok || data != string(expected) || !scanner.Scan() || scanner.Text() != "" {
			t.Fatalf("invalid SSE payload for %s", event.Type)
		}
	}
	broker.Close()
	if scanner.Scan() || scanner.Err() != nil {
		t.Fatal("closing the broker did not close the stream")
	}
}

func TestSSEBrokerDropsSlowSubscriber(t *testing.T) {
	broker := NewSSEBroker()
	slow, unsubscribe := broker.Subscribe()
	defer unsubscribe()
	fast, stop := broker.Subscribe()
	defer stop()
	for id := int64(1); id <= 100; id++ {
		broker.Publish(mcp.Event{Type: "policy_applied", DeploymentID: id})
		assertEvent(t, fast, "policy_applied", id)
	}
	if len(slow) == 0 || len(slow) >= 100 {
		t.Fatal("expected drops only for the slow subscriber")
	}
	broker.Close()
	stream, stopClosed := broker.Subscribe()
	defer stopClosed()
	if _, open := <-stream; open {
		t.Fatal("subscriptions after close must close immediately")
	}
}

type syncFunc func(context.Context) error

func (f syncFunc) SyncNow(ctx context.Context) error { return f(ctx) }

func assertEvent(t *testing.T, events <-chan mcp.Event, typ string, id int64) {
	t.Helper()
	select {
	case event := <-events:
		if event.Type != typ || event.DeploymentID != id {
			t.Fatalf("unexpected event: %+v", event)
		}
	default:
		t.Fatalf("missing event %s", typ)
	}
}

func request(t *testing.T, handler http.Handler, method, path, body string, status int, out any) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != status {
		t.Fatalf("%s %s returned %d, want %d: %s", method, path, res.Code, status, res.Body)
	}
	if out != nil {
		requireOK(t, json.Unmarshal(res.Body.Bytes(), out))
	}
}

func isolatedStore(t *testing.T) *db.Store {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	explicit := dsn != ""
	if !explicit {
		dsn = "postgres://breaker:breaker@localhost:5439/breaker?sslmode=disable"
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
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
	name := pgx.Identifier{"breaker_api_test_" + rand.Text()}.Sanitize()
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
	store, err := db.New(ctx, isolated.String())
	requireOK(t, err)
	t.Cleanup(store.Close)
	requireOK(t, store.Migrate(ctx))
	return store
}

func mockFlagsmith(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../flagsmith/testdata/environment.json")
	requireOK(t, err)
	var mu sync.Mutex
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var doc flagsmith.EnvironmentDocument
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Error("invalid mock environment")
			w.WriteHeader(500)
			return
		}
		var enabled = doc.Summary().Flags["tool_transfer_funds"].Enabled
		switch r.Method + " " + r.URL.Path {
		case "GET /environment-document/":
			_, _ = w.Write(raw)
		case "GET /projects/23/features/":
			features := []flagsmith.Feature{}
			for _, state := range doc.FeatureStates {
				features = append(features, state.Feature)
			}
			writeJSON(w, 200, features)
		case "GET /projects/23/segments/":
			writeJSON(w, 200, doc.Summary().Segments)
		case "GET /features/feature-segments/":
			type link struct {
				ID      int `json:"id"`
				Segment int `json:"segment"`
			}
			links := []link{}
			for _, segment := range doc.Project.Segments {
				for _, state := range segment.FeatureStates {
					if strconv.Itoa(state.Feature.ID) == r.URL.Query().Get("feature") {
						links = append(links, link{ID: state.Feature.ID, Segment: segment.ID})
					}
				}
			}
			writeJSON(w, 200, links)
		case "GET /environments/fixture-environment-key/featurestates/", "GET /features/featurestates/":
			states := []map[string]any{}
			appendState := func(state flagsmith.FeatureState, link int) {
				if strconv.Itoa(state.Feature.ID) == r.URL.Query().Get("feature") {
					states = append(states, map[string]any{"id": state.Feature.ID, "feature": state.Feature.ID,
						"feature_segment": link, "enabled": state.Enabled, "feature_state_value": state.Value})
				}
			}
			for _, state := range doc.FeatureStates {
				appendState(state, 0)
			}
			if r.URL.Path == "/features/featurestates/" {
				for _, segment := range doc.Project.Segments {
					for _, state := range segment.FeatureStates {
						appendState(state, state.Feature.ID)
					}
				}
			}
			writeJSON(w, 200, states)
		case "PUT /environments/fixture-environment-key/featurestates/103/":
			var update struct{ Enabled bool }
			if err := json.NewDecoder(r.Body).Decode(&update); err != nil || update.Enabled == enabled {
				t.Error("unexpected transfer switch write")
				w.WriteHeader(400)
				return
			}
			var err error
			raw, err = flagsmith.PatchEnvironmentDocument(raw, []flagsmith.PolicyOp{
				{Type: flagsmith.SetEnvironmentDefault, FeatureName: "tool_transfer_funds", Enabled: update.Enabled},
			})
			if err != nil {
				t.Error("could not update mock environment")
				w.WriteHeader(500)
				return
			}
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected Flagsmith mock route: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mock.Close)
	return mock.URL
}

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
