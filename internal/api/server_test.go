package api

import (
	"bufio"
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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	flagsmithSDK "github.com/Flagsmith/flagsmith-go-client/v5"
	"github.com/Namanjs/breaker/internal/config"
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

func TestServerRouting(t *testing.T) {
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

	for _, path := range []string{"/", "/console/example", "/assets/missing.js"} {
		if rec := get(path); rec.Code != http.StatusNotFound {
			t.Fatalf("%s returned %d, want 404", path, rec.Code)
		}
	}
	if rec := get("/healthz"); rec.Code != http.StatusOK {
		t.Fatalf("health check returned %d, want 200", rec.Code)
	}
	for _, path := range []string{"/api", "/api/orders", "/api/experiments", "/api/does-not-exist"} {
		var result map[string]string
		rec := get(path)
		if rec.Code != http.StatusNotFound || rec.Header().Get("Content-Type") != "application/json" ||
			json.Unmarshal(rec.Body.Bytes(), &result) != nil || result["error"] == "" {
			t.Fatalf("%s returned %d (%s)", path, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	// Empty CORSOrigins rejects cross-origin non-GET /api/* requests (including localhost:5173)
	// while still permitting same-origin and non-browser requests.
	for _, origin := range []string{"http://localhost:5173", "https://foreign.example"} {
		req := httptest.NewRequest(http.MethodOptions, "/api/demo/reset", nil)
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("empty CORSOrigins allowed %s with %d, want 403", origin, rec.Code)
		}
	}
	sameOrigin := httptest.NewRequest(http.MethodOptions, "/api/demo/reset", nil)
	sameOrigin.Host = "console.example"
	sameOrigin.Header.Set("Origin", "https://console.example")
	sameRec := httptest.NewRecorder()
	handler.ServeHTTP(sameRec, sameOrigin)
	if sameRec.Code != http.StatusNoContent {
		t.Fatalf("same-origin preflight returned %d, want 204", sameRec.Code)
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
		Assistant:   copilot.NewRuleAssistant(llm.NewClient(llmServer.URL, "fixture-token", "", 0)),
		Broker:      broker,
		Gateway:     http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) }),
		Poller:      syncFunc(func(context.Context) error { syncs.Add(1); return nil }),
		CORSOrigins: []string{"http://localhost:5173", "http://127.0.0.1:5173"},
	}
	handler := server.Handler()
	t.Run("read_routes_and_cors", func(t *testing.T) {
		request(t, handler, "POST", "/mcp", "", 202, nil)
		var health map[string]string
		request(t, handler, "GET", "/healthz", "", 200, &health)
		if health["status"] != "ok" {
			t.Fatal(health)
		}
		var records []db.OpsRecord
		request(t, handler, "GET", "/api/records", "", 200, &records)
		if len(records) != 10 {
			t.Fatalf("records endpoint returned %d records, want 10", len(records))
		}
		var runs []db.RunWithCalls
		request(t, handler, "GET", "/api/traces?source=seeded", "", 200, &runs)
		if len(runs) != 6 || runs[0].Source != "seeded" || len(runs[0].Calls) == 0 {
			t.Fatal("expected seeded traces with calls")
		}
		request(t, handler, "GET", "/api/traces", "", 200, &runs)
		if len(runs) != 6 {
			t.Fatalf("unexpected traces count: %+v", runs)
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

		// Direct unreviewed apply without review_id must be rejected.
		var missingReviewErr map[string]string
		request(t, handler, "POST", "/api/policies/apply",
			`{"prompt":"Stop transfers","summary":"Disable transfers","rationale":"Emergency pause","ops":`+killOps+`}`,
			400, &missingReviewErr)
		if !strings.Contains(missingReviewErr["error"], "review_id is required") {
			t.Fatalf("unexpected missing review_id error: %+v", missingReviewErr)
		}

		var createdReview struct {
			Review db.PolicyReview `json:"review"`
		}
		request(t, handler, "POST", "/api/reviews",
			`{"prompt":"Stop transfers","summary":"Disable transfers","rationale":"Emergency pause","ops":`+killOps+`}`,
			200, &createdReview)

		var applied struct {
			Review     db.PolicyReview        `json:"review"`
			Deployment db.PolicyDeployment    `json:"deployment"`
			Result     flagsmith.ApplyResult  `json:"apply_result"`
			DryRun     flagsmith.DryRunReport `json:"dry_run"`
		}
		body := fmt.Sprintf(`{"review_id":%d,"prompt":"Stop transfers","summary":"Disable transfers","rationale":"Emergency pause","ops":%s}`,
			createdReview.Review.ID, killOps)
		request(t, handler, "POST", "/api/policies/apply", body, 200, &applied)
		id := applied.Deployment.ID
		stored, err := store.GetPolicyDeployment(t.Context(), id)
		requireOK(t, err)
		var before []flagsmith.PolicyOp
		requireOK(t, json.Unmarshal(stored.BeforeSnapshotJSON, &before))
		var report flagsmith.DryRunReport
		requireOK(t, json.Unmarshal(stored.WhatIfSummaryJSON, &report))
		if stored.Status != "applied" || stored.ApprovalMode != "human_approved" || stored.Prompt != "Stop transfers" ||
			stored.ReviewID == nil || *stored.ReviewID != createdReview.Review.ID ||
			len(before) != 1 || !before[0].Enabled ||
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

func TestDualApprovalAPI(t *testing.T) {
	store := isolatedStore(t)
	_, err := seed.SeedAll(t.Context(), store)
	requireOK(t, err)
	edgeURL, setAutoApprove, writeCount := newStatefulMockFlagsmith(t)
	edge := flagsmith.NewEdgeClient(edgeURL, "fixture-server")

	var llmProposal atomic.Value
	llmProposal.Store(`{"summary":"Cap standard transfers","rationale":"Escalate larger transfers","ops":` + capOps + `}`)
	llmServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"choices": []map[string]any{{"message": llm.Message{Role: "assistant", Content: llmProposal.Load().(string)}}}})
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

	t.Run("policy_auto_approve_off_holds_draft", func(t *testing.T) {
		setAutoApprove(false)
		beforeWrites := writeCount()
		var resp draftResponse
		request(t, handler, "POST", "/api/assistant/draft", `{"prompt":"Cap standard transfers at $50"}`, 200, &resp)
		if resp.AutoApplied || resp.Deployment != nil || resp.ApplyResult != nil ||
			resp.AutoApprove.FlagEnabled || !resp.AutoApprove.Eligible || resp.AutoApprove.Mode != "human_required" ||
			resp.Review == nil || resp.Review.Status != "pending" || resp.Review.ReportHash == "" ||
			resp.Review.BaselineEnvRevision == "" || resp.Review.TraceFingerprint == "" {
			t.Fatalf("unexpected draft response with flag OFF: %+v", resp)
		}
		deployments, err := store.ListPolicyDeployments(t.Context())
		requireOK(t, err)
		if len(deployments) != 0 || writeCount() != beforeWrites {
			t.Fatalf("expected zero deployments and zero Flagsmith writes, got %d deployments, %d writes", len(deployments), writeCount()-beforeWrites)
		}
	})

	t.Run("policy_auto_approve_on_safe_cap_auto_applies_and_reverts", func(t *testing.T) {
		setAutoApprove(true)
		events, unsubscribe := broker.Subscribe()
		defer unsubscribe()

		var resp draftResponse
		request(t, handler, "POST", "/api/assistant/draft", `{"prompt":"Cap standard transfers at $50"}`, 200, &resp)
		if !resp.AutoApplied || resp.Deployment == nil || resp.ApplyResult == nil || resp.Review == nil ||
			!resp.AutoApprove.FlagEnabled || !resp.AutoApprove.Eligible || resp.AutoApprove.Mode != "autonomous_guard" ||
			resp.Deployment.ApprovalMode != "autonomous_guard" || resp.Deployment.Status != "applied" || !resp.ApplyResult.Synced ||
			resp.Deployment.ReviewID == nil || *resp.Deployment.ReviewID != resp.Review.ID || resp.Deployment.ApprovedBy != "policy_auto_approve" ||
			resp.Review.Status != "approved" || resp.Review.ReviewedBy == nil || *resp.Review.ReviewedBy != "policy_auto_approve" ||
			resp.Review.DeploymentID == nil || *resp.Review.DeploymentID != resp.Deployment.ID {
			t.Fatalf("unexpected auto-apply draft response: %+v", resp)
		}
		id := resp.Deployment.ID
		stored, err := store.GetPolicyDeployment(t.Context(), id)
		requireOK(t, err)
		if stored.ApprovalMode != "autonomous_guard" || stored.Status != "applied" ||
			stored.ReviewID == nil || *stored.ReviewID != resp.Review.ID || stored.ApprovedBy != "policy_auto_approve" {
			t.Fatalf("stored deployment mismatch: %+v", stored)
		}
		assertEvent(t, events, "policy_applied", id)

		var reverted struct {
			Deployment db.PolicyDeployment   `json:"deployment"`
			Result     flagsmith.ApplyResult `json:"revert_result"`
		}
		request(t, handler, "POST", fmt.Sprintf("/api/policies/%d/revert", id), "", 200, &reverted)
		if reverted.Deployment.Status != "rolled_back" || reverted.Deployment.ApprovalMode != "autonomous_guard" || !reverted.Result.Synced {
			t.Fatalf("unexpected revert response: %+v", reverted)
		}
		assertEvent(t, events, "policy_reverted", id)
		for _, ov := range reverted.Result.Summary.Overrides {
			if ov.FeatureName == "policy_transfer_funds" && ov.SegmentName == "standard_accounts" {
				t.Fatalf("standard_accounts override was not reverted: %+v", ov)
			}
		}
	})

	t.Run("policy_auto_approve_on_reckless_vip_proposal_held", func(t *testing.T) {
		setAutoApprove(true)
		llmProposal.Store(`{"summary":"Disable all transfers","rationale":"Emergency global block","ops":` + killOps + `}`)
		beforeWrites := writeCount()
		deploymentsBefore, err := store.ListPolicyDeployments(t.Context())
		requireOK(t, err)

		var resp draftResponse
		request(t, handler, "POST", "/api/assistant/draft", `{"prompt":"Disable transfers"}`, 200, &resp)
		if resp.AutoApplied || resp.Deployment != nil || resp.ApplyResult != nil ||
			!resp.AutoApprove.FlagEnabled || resp.AutoApprove.Eligible || resp.AutoApprove.Mode != "human_required" ||
			resp.AutoApprove.ProtectedBlocked != 1 {
			t.Fatalf("expected reckless VIP proposal to be held for human review, got %+v", resp)
		}
		deploymentsAfter, err := store.ListPolicyDeployments(t.Context())
		requireOK(t, err)
		if len(deploymentsAfter) != len(deploymentsBefore) || writeCount() != beforeWrites {
			t.Fatalf("expected no new deployment and zero Flagsmith writes, got %d->%d deployments, %d writes",
				len(deploymentsBefore), len(deploymentsAfter), writeCount()-beforeWrites)
		}
	})
}

func TestConsoleMissingKeys(t *testing.T) {
	broker := NewSSEBroker()
	defer broker.Close()
	handler := (&Server{Gateway: http.NotFoundHandler(), Broker: broker}).Handler()
	for _, tc := range []struct{ path, body, setting string }{
		{"/api/assistant/draft", `{"prompt":"Cap transfers"}`, "COPILOT_LLM_API_KEY"},
		{"/api/policies/apply", `{"ops":` + killOps + `}`, "FLAGSMITH_ORG_API_KEY"},
		{"/api/reviews/1/approve", `{"reviewed_by":"alice@ops"}`, "FLAGSMITH_ORG_API_KEY"},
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
	store, _ := isolatedStoreAndDSN(t)
	return store
}

func isolatedStoreAndDSN(t *testing.T) (*db.Store, string) {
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
	return store, isolated.String()
}

func mockFlagsmith(t *testing.T) string {
	t.Helper()
	url, _, _ := newStatefulMockFlagsmith(t)
	return url
}

func newStatefulMockFlagsmith(t *testing.T) (string, func(bool), func() int) {
	t.Helper()
	raw, err := os.ReadFile("../flagsmith/testdata/environment.json")
	requireOK(t, err)
	var mu sync.Mutex
	var writes int
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var doc flagsmith.EnvironmentDocument
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Error("invalid mock environment")
			w.WriteHeader(500)
			return
		}
		featureNameByID := func(id int) string {
			for _, state := range doc.FeatureStates {
				if state.Feature.ID == id {
					return state.Feature.Name
				}
			}
			return ""
		}
		segmentNameByID := func(id int) string {
			for _, segment := range doc.Project.Segments {
				if segment.ID == id {
					return segment.Name
				}
			}
			return ""
		}
		linkID := func(segmentID, featureID int) int {
			return segmentID*1000 + featureID
		}
		if r.Method != http.MethodGet {
			writes++
		}
		var enabled = doc.Summary().Flags["tool_transfer_funds"].Enabled
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/environment-document/":
			_, _ = w.Write(raw)
		case r.Method == http.MethodPost && r.URL.Path == "/identities/":
			var identity flagsmithSDK.IdentityTraits
			if err := json.NewDecoder(r.Body).Decode(&identity); err != nil || !identity.Transient {
				w.WriteHeader(400)
				return
			}
			traits := make(map[string]any, len(identity.Traits))
			for _, trait := range identity.Traits {
				traits[trait.TraitKey] = trait.TraitValue
			}
			offline, err := flagsmith.NewOfflineClient(raw)
			if err != nil {
				w.WriteHeader(500)
				return
			}
			defer offline.Close(r.Context())
			result, err := flagsmith.EvaluateOffline(r.Context(), offline, identity.Identifier, traits)
			if err != nil {
				w.WriteHeader(500)
				return
			}
			states := make([]flagsmith.FeatureState, 0, len(result.Flags))
			for name, flag := range result.Flags {
				states = append(states, flagsmith.FeatureState{Feature: flagsmith.Feature{Name: name}, Enabled: flag.Enabled, Value: flag.Value})
			}
			writeJSON(w, 200, map[string]any{"flags": states, "matched_segments": result.MatchedSegments})
		case r.Method == http.MethodGet && r.URL.Path == "/projects/23/features/":
			features := []flagsmith.Feature{}
			for _, state := range doc.FeatureStates {
				features = append(features, state.Feature)
			}
			writeJSON(w, 200, features)
		case r.Method == http.MethodGet && r.URL.Path == "/projects/23/segments/":
			writeJSON(w, 200, doc.Summary().Segments)
		case r.Method == http.MethodGet && r.URL.Path == "/features/feature-segments/":
			type link struct {
				ID       int `json:"id"`
				Segment  int `json:"segment"`
				Priority int `json:"priority"`
			}
			links := []link{}
			for _, segment := range doc.Project.Segments {
				for _, state := range segment.FeatureStates {
					if strconv.Itoa(state.Feature.ID) == r.URL.Query().Get("feature") {
						prio := 0
						if state.FeatureSegment != nil {
							prio = state.FeatureSegment.Priority
						}
						links = append(links, link{ID: linkID(segment.ID, state.Feature.ID), Segment: segment.ID, Priority: prio})
					}
				}
			}
			writeJSON(w, 200, links)
		case r.Method == http.MethodPost && r.URL.Path == "/features/feature-segments/":
			var body struct {
				Feature     int `json:"feature"`
				Segment     int `json:"segment"`
				Environment int `json:"environment"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Feature <= 0 || body.Segment <= 0 {
				w.WriteHeader(400)
				return
			}
			writeJSON(w, 201, map[string]int{"id": linkID(body.Segment, body.Feature), "segment": body.Segment, "priority": 0})
		case r.Method == http.MethodPost && r.URL.Path == "/features/feature-segments/update-priorities/":
			var updates []struct {
				ID       int `json:"id"`
				Priority int `json:"priority"`
			}
			if err := json.NewDecoder(r.Body).Decode(&updates); err != nil {
				w.WriteHeader(400)
				return
			}
			for _, u := range updates {
				segID, featID := u.ID/1000, u.ID%1000
				featName, segName := featureNameByID(featID), segmentNameByID(segID)
				for _, segment := range doc.Project.Segments {
					if segment.ID != segID {
						continue
					}
					for _, state := range segment.FeatureStates {
						if state.Feature.ID != featID {
							continue
						}
						var cfg json.RawMessage
						if state.Value != nil {
							cfg, _ = json.Marshal(state.Value)
						}
						raw, err = flagsmith.PatchEnvironmentDocument(raw, []flagsmith.PolicyOp{{
							Type: flagsmith.UpsertSegmentOverride, FeatureName: featName, SegmentName: segName,
							Priority: u.Priority, Enabled: state.Enabled, RemoteConfig: cfg,
						}})
						if err != nil {
							w.WriteHeader(500)
							return
						}
					}
				}
			}
			writeJSON(w, 200, updates)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/features/feature-segments/"):
			trimmed := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/features/feature-segments/"), "/")
			id, err := strconv.Atoi(trimmed)
			if err != nil || id <= 0 {
				w.WriteHeader(400)
				return
			}
			segName, featName := segmentNameByID(id/1000), featureNameByID(id%1000)
			if segName != "" && featName != "" {
				raw, err = flagsmith.PatchEnvironmentDocument(raw, []flagsmith.PolicyOp{{
					Type: flagsmith.RemoveSegmentOverride, FeatureName: featName, SegmentName: segName,
				}})
				if err != nil {
					w.WriteHeader(500)
					return
				}
			}
			w.WriteHeader(204)
		case r.Method == http.MethodGet && (r.URL.Path == "/environments/fixture-environment-key/featurestates/" || r.URL.Path == "/features/featurestates/"):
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
						appendState(state, linkID(segment.ID, state.Feature.ID))
					}
				}
			}
			writeJSON(w, 200, states)
		case r.Method == http.MethodPost && r.URL.Path == "/features/featurestates/":
			var body struct {
				Environment       int  `json:"environment"`
				Feature           int  `json:"feature"`
				FeatureSegment    int  `json:"feature_segment"`
				Enabled           bool `json:"enabled"`
				FeatureStateValue struct {
					Type   string  `json:"type"`
					String *string `json:"string_value"`
				} `json:"feature_state_value"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(400)
				return
			}
			featName := featureNameByID(body.Feature)
			segName := segmentNameByID(body.FeatureSegment / 1000)
			var cfg json.RawMessage
			if body.FeatureStateValue.String != nil {
				cfg, _ = json.Marshal(*body.FeatureStateValue.String)
			}
			raw, err = flagsmith.PatchEnvironmentDocument(raw, []flagsmith.PolicyOp{{
				Type: flagsmith.UpsertSegmentOverride, FeatureName: featName, SegmentName: segName,
				Priority: 0, Enabled: body.Enabled, RemoteConfig: cfg,
			}})
			if err != nil {
				w.WriteHeader(500)
				return
			}
			writeJSON(w, 201, map[string]any{"id": body.FeatureSegment})
		case r.Method == http.MethodPut && r.URL.Path == "/environments/fixture-environment-key/featurestates/106/":
			var body struct {
				Enabled bool   `json:"enabled"`
				Value   string `json:"feature_state_value"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(400)
				return
			}
			raw, err = flagsmith.PatchEnvironmentDocument(raw, []flagsmith.PolicyOp{{
				Type: flagsmith.SetEnvironmentDefault, FeatureName: "agent_guardrails",
				Enabled: body.Enabled, RemoteConfig: json.RawMessage(body.Value),
			}})
			if err != nil {
				w.WriteHeader(500)
				return
			}
			w.WriteHeader(204)
		case r.Method == http.MethodPut && r.URL.Path == "/environments/fixture-environment-key/featurestates/103/":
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
			t.Errorf("unexpected Flagsmith mock route: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mock.Close)
	setAutoApprove := func(enabled bool) {
		mu.Lock()
		defer mu.Unlock()
		var docMap map[string]any
		requireOK(t, json.Unmarshal(raw, &docMap))
		states, _ := docMap["feature_states"].([]any)
		for _, entry := range states {
			state, _ := entry.(map[string]any)
			feature, _ := state["feature"].(map[string]any)
			if feature["name"] == flagsmith.AutoApproveFlag {
				state["enabled"] = enabled
			}
		}
		updated, err := json.Marshal(docMap)
		requireOK(t, err)
		raw = updated
	}
	writeCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return writes
	}
	return mock.URL, setAutoApprove, writeCount
}

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestPolicyReviewsAndDriftSafety(t *testing.T) {
	store := isolatedStore(t)
	_, err := seed.SeedAll(t.Context(), store)
	requireOK(t, err)
	edgeURL, setAutoApprove, writeCount := newStatefulMockFlagsmith(t)
	edge := flagsmith.NewEdgeClient(edgeURL, "fixture-server")
	broker := NewSSEBroker()
	defer broker.Close()

	var syncs atomic.Int32
	server := &Server{
		Store:      store,
		Edge:       edge,
		Management: flagsmith.NewManagementClient(edgeURL, "fixture-org", edge),
		Broker:     broker,
		Gateway:    http.NotFoundHandler(),
		Poller:     syncFunc(func(context.Context) error { syncs.Add(1); return nil }),
	}
	handler := server.Handler()

	// 1. Create reviews via POST /api/dry-run and POST /api/reviews.
	var dryRunResp struct {
		flagsmith.DryRunReport
		Review *db.PolicyReview `json:"review"`
	}
	request(t, handler, "POST", "/api/dry-run", `{"prompt":"Dry-run cap","summary":"Cap $50","ops":`+capOps+`}`, 200, &dryRunResp)
	if dryRunResp.Review == nil || dryRunResp.Review.Status != "pending" ||
		len(dryRunResp.Review.ReportHash) != 64 || len(dryRunResp.Review.BaselineEnvRevision) != 64 ||
		len(dryRunResp.Review.TraceFingerprint) != 64 || dryRunResp.BlockedCount != 2 {
		t.Fatalf("unexpected dry-run review response: %+v", dryRunResp)
	}

	var createResp struct {
		Review db.PolicyReview        `json:"review"`
		DryRun flagsmith.DryRunReport `json:"dry_run"`
	}
	request(t, handler, "POST", "/api/reviews",
		`{"prompt":"Cap standard transfers","summary":"Standard $50 cap","rationale":"Prevent large standard transfers","ops":`+capOps+`}`,
		200, &createResp)
	rev1 := createResp.Review
	if rev1.Status != "pending" || rev1.ReportHash != dryRunResp.Review.ReportHash ||
		rev1.BaselineEnvRevision != dryRunResp.Review.BaselineEnvRevision ||
		rev1.TraceFingerprint != dryRunResp.Review.TraceFingerprint ||
		len(rev1.ReviewedCallIDs) != 15 {
		t.Fatalf("unexpected created review: %+v", rev1)
	}

	// GET /api/reviews (newest-first) and GET /api/reviews/{id}
	var listed []db.PolicyReview
	request(t, handler, "GET", "/api/reviews", "", 200, &listed)
	if len(listed) != 2 || listed[0].ID != rev1.ID || listed[1].ID != dryRunResp.Review.ID {
		t.Fatalf("unexpected reviews list order: %+v", listed)
	}
	var fetched db.PolicyReview
	request(t, handler, "GET", fmt.Sprintf("/api/reviews/%d", rev1.ID), "", 200, &fetched)
	if fetched.ID != rev1.ID || fetched.ReportHash != rev1.ReportHash {
		t.Fatalf("fetched review mismatch: %+v", fetched)
	}
	request(t, handler, "GET", "/api/reviews/0", "", 400, nil)
	request(t, handler, "GET", "/api/reviews/999999", "", 404, nil)

	// 2. Mid-review Flagsmith drift -> 409 REVIEW_DRIFTED, no Flagsmith writes, old review superseded.
	setAutoApprove(true)
	writesBefore := writeCount()
	var flagDrift reviewDriftResponse
	request(t, handler, "POST", fmt.Sprintf("/api/reviews/%d/approve", rev1.ID), `{"reviewed_by":"naman@ops"}`, 409, &flagDrift)
	if flagDrift.Code != "REVIEW_DRIFTED" || flagDrift.SupersededReviewID == nil || *flagDrift.SupersededReviewID != rev1.ID ||
		flagDrift.FreshReview == nil || flagDrift.FreshReview.Status != "pending" ||
		flagDrift.FreshReview.BaselineEnvRevision == rev1.BaselineEnvRevision ||
		flagDrift.FreshReview.ReportHash == rev1.ReportHash ||
		flagDrift.DryRun == nil || flagDrift.DryRun.BlockedCount != 2 {
		t.Fatalf("unexpected Flagsmith drift response: %+v", flagDrift)
	}
	if writeCount() != writesBefore {
		t.Fatalf("expected 0 Flagsmith writes on Flagsmith drift, got %d", writeCount()-writesBefore)
	}
	var oldAfterFlagDrift db.PolicyReview
	request(t, handler, "GET", fmt.Sprintf("/api/reviews/%d", rev1.ID), "", 200, &oldAfterFlagDrift)
	if oldAfterFlagDrift.Status != "superseded" || oldAfterFlagDrift.SupersededByReviewID == nil ||
		*oldAfterFlagDrift.SupersededByReviewID != flagDrift.FreshReview.ID {
		t.Fatalf("old review was not superseded properly: %+v", oldAfterFlagDrift)
	}
	// Approving a superseded review must return 409 Conflict without creating another review.
	request(t, handler, "POST", fmt.Sprintf("/api/reviews/%d/approve", rev1.ID), `{"reviewed_by":"naman@ops"}`, 409, nil)

	// 3. Unrelated new live traffic (both a new run AND a new step on an existing reviewed run)
	// must NOT cause 409 REVIEW_DRIFTED because the review froze exact tool-call IDs.
	fresh1 := *flagDrift.FreshReview
	seededRuns, err := store.ListRecentRunsWithCalls(t.Context(), "seeded", 1)
	requireOK(t, err)
	if len(seededRuns) == 0 {
		t.Fatal("expected seeded runs")
	}
	requireOK(t, store.UpsertAgentRun(t.Context(), db.AgentRun{
		RunID: "live-drift-1", Source: "live", AgentID: "finance-bot", Env: "prod",
		RecordID: "REC-2002", Tier: "standard", TaskID: "task-drift-1", RequestMessage: "Transfer $400", Status: "completed",
	}))
	_, err = store.InsertToolCall(t.Context(), db.ToolCall{
		RunID: "live-drift-1", StepIndex: 1, ToolName: "transfer_funds", Decision: "ALLOWED",
		ArgumentsJSON:      json.RawMessage(`{"record_id":"REC-2002","amount":400}`),
		ResolvedTraitsJSON: json.RawMessage(`{"agent_id":"finance-bot","env":"prod","account_tier":"standard","amount":400}`),
		ResponseJSON:       json.RawMessage(`{}`), DependencyKind: "independent",
	})
	requireOK(t, err)
	_, err = store.InsertToolCall(t.Context(), db.ToolCall{
		RunID: seededRuns[0].RunID, StepIndex: 99, ToolName: "transfer_funds", Decision: "ALLOWED",
		ArgumentsJSON:      json.RawMessage(`{"record_id":"REC-2002","amount":400}`),
		ResolvedTraitsJSON: json.RawMessage(`{"agent_id":"finance-bot","env":"prod","account_tier":"standard","amount":400}`),
		ResponseJSON:       json.RawMessage(`{}`), DependencyKind: "independent",
	})
	requireOK(t, err)

	// 4. Approve fresh1 cleanly despite new live traffic; frozen report still has BlockedCount == 2.
	events, unsubscribe := broker.Subscribe()
	defer unsubscribe()
	var approvedResp struct {
		Review      db.PolicyReview        `json:"review"`
		Deployment  db.PolicyDeployment    `json:"deployment"`
		ApplyResult flagsmith.ApplyResult  `json:"apply_result"`
		DryRun      flagsmith.DryRunReport `json:"dry_run"`
	}
	request(t, handler, "POST", fmt.Sprintf("/api/reviews/%d/approve", fresh1.ID), `{"reviewed_by":"naman@ops"}`, 200, &approvedResp)
	if approvedResp.Review.Status != "approved" || approvedResp.Review.ReviewedBy == nil || *approvedResp.Review.ReviewedBy != "naman@ops" ||
		approvedResp.Review.DeploymentID == nil || *approvedResp.Review.DeploymentID != approvedResp.Deployment.ID ||
		approvedResp.Deployment.ReviewID == nil || *approvedResp.Deployment.ReviewID != fresh1.ID ||
		approvedResp.Deployment.ApprovedBy != "naman@ops" || !approvedResp.ApplyResult.Synced ||
		approvedResp.DryRun.BlockedCount != 2 {
		t.Fatalf("unexpected approve response: %+v", approvedResp)
	}
	assertEvent(t, events, "policy_applied", approvedResp.Deployment.ID)
	if approvedResp.Deployment.EffectivePolicyRevision == "" {
		t.Fatalf("expected non-empty EffectivePolicyRevision on approved deployment: %+v", approvedResp.Deployment)
	}

	// Re-approving an already-approved review returns 409 Conflict.
	request(t, handler, "POST", fmt.Sprintf("/api/reviews/%d/approve", fresh1.ID), `{"reviewed_by":"other@ops"}`, 409, nil)

	// 4a. Empty live run (0 tool calls) must NOT cause 409 REVIEW_DRIFTED loop on approval.
	requireOK(t, store.UpsertAgentRun(t.Context(), db.AgentRun{
		RunID: "live-empty-run", Source: "live", AgentID: "finance-bot", Env: "prod",
		RecordID: "REC-2002", Tier: "standard", TaskID: "task-empty-1", Status: "stopped",
	}))
	var emptyRunReview struct {
		Review db.PolicyReview `json:"review"`
	}
	request(t, handler, "POST", "/api/reviews",
		`{"prompt":"Empty run approval check","summary":"Pause transfers","rationale":"Ensure empty run does not drift","ops":`+killOps+`}`,
		200, &emptyRunReview)
	var emptyRunApproved struct {
		Review     db.PolicyReview     `json:"review"`
		Deployment db.PolicyDeployment `json:"deployment"`
	}
	request(t, handler, "POST", fmt.Sprintf("/api/reviews/%d/approve", emptyRunReview.Review.ID), `{"reviewed_by":"naman@ops"}`, 200, &emptyRunApproved)
	if emptyRunApproved.Review.Status != "approved" {
		t.Fatalf("expected approval with empty live run to succeed, got %+v", emptyRunApproved)
	}
	// Revert the kill switch so subsequent steps start from the previous baseline.
	request(t, handler, "POST", fmt.Sprintf("/api/policies/%d/revert", emptyRunApproved.Deployment.ID), "", 200, nil)

	// 4b. Vanishing/mutating an underlying frozen call STILL triggers 409 REVIEW_DRIFTED.
	var vanishCreate struct {
		Review db.PolicyReview `json:"review"`
	}
	request(t, handler, "POST", "/api/reviews",
		`{"prompt":"Kill switch check","summary":"Pause transfers","rationale":"Test vanished call drift","ops":`+killOps+`}`,
		200, &vanishCreate)
	if len(vanishCreate.Review.ReviewedCallIDs) != 17 {
		t.Fatalf("expected 17 frozen call IDs, got %d", len(vanishCreate.Review.ReviewedCallIDs))
	}
	requireOK(t, store.DeleteLiveRuns(t.Context()))
	writesBefore = writeCount()
	var traceDrift reviewDriftResponse
	request(t, handler, "POST", fmt.Sprintf("/api/reviews/%d/approve", vanishCreate.Review.ID), `{"reviewed_by":"naman@ops"}`, 409, &traceDrift)
	if traceDrift.Code != "REVIEW_DRIFTED" || traceDrift.SupersededReviewID == nil || *traceDrift.SupersededReviewID != vanishCreate.Review.ID ||
		traceDrift.FreshReview == nil || traceDrift.FreshReview.Status != "pending" ||
		traceDrift.FreshReview.BaselineEnvRevision != vanishCreate.Review.BaselineEnvRevision ||
		traceDrift.FreshReview.TraceFingerprint == vanishCreate.Review.TraceFingerprint ||
		traceDrift.FreshReview.ReportHash == vanishCreate.Review.ReportHash ||
		len(traceDrift.FreshReview.ReviewedCallIDs) != 16 {
		t.Fatalf("unexpected vanished-call drift response: %+v", traceDrift)
	}
	if writeCount() != writesBefore {
		t.Fatalf("expected 0 Flagsmith writes on trace drift, got %d", writeCount()-writesBefore)
	}

	// 5. Verify X-Operator-Id header fallback and POST /api/policies/apply with review_id / expected_report_hash.
	var reviewForApply struct {
		Review db.PolicyReview `json:"review"`
	}
	request(t, handler, "POST", "/api/reviews",
		`{"prompt":"Toggle kill switch","summary":"Pause transfers","rationale":"Test header operator","ops":`+killOps+`}`,
		200, &reviewForApply)

	// Drift check via POST /api/policies/apply with wrong expected_report_hash.
	request(t, handler, "POST", "/api/policies/apply",
		fmt.Sprintf(`{"review_id":%d,"expected_report_hash":"stale-hash","ops":%s}`, reviewForApply.Review.ID, killOps),
		409, nil)

	// Approve via POST /api/policies/apply with review_id + X-Operator-Id header.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/policies/apply",
		strings.NewReader(fmt.Sprintf(`{"review_id":%d,"expected_report_hash":%q,"ops":%s}`,
			reviewForApply.Review.ID, reviewForApply.Review.ReportHash, killOps)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Operator-Id", "alice@ops")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("POST /api/policies/apply with review_id returned %d: %s", res.Code, res.Body)
	}
	var applyWithReview struct {
		Review     db.PolicyReview     `json:"review"`
		Deployment db.PolicyDeployment `json:"deployment"`
	}
	requireOK(t, json.Unmarshal(res.Body.Bytes(), &applyWithReview))
	if applyWithReview.Review.Status != "approved" || applyWithReview.Review.ReviewedBy == nil ||
		*applyWithReview.Review.ReviewedBy != "alice@ops" ||
		applyWithReview.Deployment.ReviewID == nil || *applyWithReview.Deployment.ReviewID != reviewForApply.Review.ID ||
		applyWithReview.Deployment.ApprovedBy != "alice@ops" {
		t.Fatalf("unexpected apply-with-review response: %+v", applyWithReview)
	}

	// 6. Pre-publish concurrency drift (ErrBaselineDrifted) right before ApplyOpsWithBaselineCheck writes.
	// Revert kill switch first so the new review proposes disabling it again.
	request(t, handler, "POST", fmt.Sprintf("/api/policies/%d/revert", applyWithReview.Deployment.ID), "", 200, nil)
	var raceReviewResp struct {
		Review db.PolicyReview `json:"review"`
	}
	request(t, handler, "POST", "/api/reviews",
		`{"prompt":"Race check","summary":"Kill switch","rationale":"Test pre-publish drift","ops":`+killOps+`}`,
		200, &raceReviewResp)

	// Intercept Edge GET /environment-document/ so the 1st fetch inside approveReview sees
	// the unmutated doc, then flips auto_approve out-of-band before the 2nd fetch inside ApplyOpsWithBaselineCheck!
	var edgeReads atomic.Int32
	raceProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/environment-document/" {
			if edgeReads.Add(1) == 2 {
				setAutoApprove(false)
			}
		}
		target, err := url.Parse(edgeURL + r.URL.RequestURI())
		if err != nil {
			w.WriteHeader(500)
			return
		}
		proxyReq, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), r.Body)
		if err != nil {
			w.WriteHeader(500)
			return
		}
		proxyReq.Header = r.Header.Clone()
		resp, err := http.DefaultClient.Do(proxyReq)
		if err != nil {
			w.WriteHeader(502)
			return
		}
		defer resp.Body.Close()
		for k, vs := range resp.Header {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	defer raceProxy.Close()

	raceEdge := flagsmith.NewEdgeClient(raceProxy.URL, "fixture-server")
	raceServer := &Server{
		Store:      store,
		Edge:       raceEdge,
		Management: flagsmith.NewManagementClient(edgeURL, "fixture-org", raceEdge),
		Broker:     broker,
		Gateway:    http.NotFoundHandler(),
	}
	writesBefore = writeCount()
	var raceDriftResp reviewDriftResponse
	request(t, raceServer.Handler(), "POST", fmt.Sprintf("/api/reviews/%d/approve", raceReviewResp.Review.ID), "", 409, &raceDriftResp)
	if raceDriftResp.Code != "REVIEW_DRIFTED" || raceDriftResp.SupersededReviewID == nil ||
		*raceDriftResp.SupersededReviewID != raceReviewResp.Review.ID ||
		raceDriftResp.FreshReview == nil || raceDriftResp.FreshReview.Status != "pending" {
		t.Fatalf("expected REVIEW_DRIFTED on pre-publish ErrBaselineDrifted, got %+v", raceDriftResp)
	}
	if writeCount() != writesBefore {
		t.Fatalf("expected 0 Flagsmith writes on pre-publish ErrBaselineDrifted, got %d", writeCount()-writesBefore)
	}

	// 7. POST /api/demo/reset cleanly clears policy_reviews + policy_deployments with linked FKs.
	request(t, handler, "POST", "/api/demo/reset", "", 200, nil)
	var remainingReviews []db.PolicyReview
	request(t, handler, "GET", "/api/reviews", "", 200, &remainingReviews)
	var remainingDeployments []db.PolicyDeployment
	request(t, handler, "GET", "/api/deployments", "", 200, &remainingDeployments)
	if len(remainingReviews) != 0 || len(remainingDeployments) != 0 {
		t.Fatalf("expected demo reset to clear reviews and deployments, got %d reviews, %d deployments",
			len(remainingReviews), len(remainingDeployments))
	}
}

func TestDeploymentVerificationAPI(t *testing.T) {
	store := isolatedStore(t)
	_, err := seed.SeedAll(t.Context(), store)
	requireOK(t, err)
	edgeURL := mockFlagsmith(t)
	edge := flagsmith.NewEdgeClient(edgeURL, "fixture-server")
	broker := NewSSEBroker()
	defer broker.Close()

	server := &Server{
		Store:      store,
		Edge:       edge,
		Management: flagsmith.NewManagementClient(edgeURL, "fixture-org", edge),
		Broker:     broker,
		Gateway:    http.NotFoundHandler(),
	}
	handler := server.Handler()

	request(t, handler, "GET", "/api/deployments/0/verify", "", 400, nil)
	request(t, handler, "GET", "/api/deployments/999999/verify", "", 404, nil)

	var createResp struct {
		Review db.PolicyReview `json:"review"`
	}
	request(t, handler, "POST", "/api/reviews",
		`{"prompt":"Cap standard transfers","summary":"Standard $50 cap","rationale":"Verify API","ops":`+capOps+`}`,
		200, &createResp)

	var approvedResp struct {
		Deployment db.PolicyDeployment `json:"deployment"`
	}
	request(t, handler, "POST", fmt.Sprintf("/api/reviews/%d/approve", createResp.Review.ID), `{"reviewed_by":"sre@ops"}`, 200, &approvedResp)
	dep := approvedResp.Deployment
	if dep.EffectivePolicyRevision == "" {
		t.Fatalf("expected non-empty EffectivePolicyRevision on approved deployment: %+v", dep)
	}

	var preVerify flagsmith.DeploymentVerification
	request(t, handler, "GET", fmt.Sprintf("/api/deployments/%d/verify", dep.ID), "", 200, &preVerify)
	if preVerify.Status != "insufficient_evidence" || preVerify.MatchingAttempts != 0 ||
		preVerify.EffectivePolicyRevision != dep.EffectivePolicyRevision {
		t.Fatalf("unexpected pre-traffic verification: %+v", preVerify)
	}

	requireOK(t, store.UpsertAgentRun(t.Context(), db.AgentRun{
		RunID: "live-verify-1", Source: "live", AgentID: "finance-bot", Env: "prod", Tier: "standard", Status: "completed",
	}))
	_, err = store.InsertToolCall(t.Context(), db.ToolCall{
		RunID: "live-verify-1", StepIndex: 1, ToolName: "transfer_funds", Decision: "ALLOWED",
		ArgumentsJSON:      json.RawMessage(`{"record_id":"REC-2002","amount":400}`),
		ResolvedTraitsJSON: json.RawMessage(`{"agent_id":"finance-bot","env":"prod","account_tier":"standard","amount":400}`),
		ResponseJSON:       json.RawMessage(`{}`), DependencyKind: "independent", PolicyRevision: "stale-rev",
	})
	requireOK(t, err)
	policyFlag := "policy_transfer_funds"
	_, err = store.InsertToolCall(t.Context(), db.ToolCall{
		RunID: "live-verify-1", StepIndex: 2, ToolName: "transfer_funds", Decision: "BLOCKED_REMOTE_CONFIG",
		MatchedFlag:        &policyFlag,
		ArgumentsJSON:      json.RawMessage(`{"record_id":"REC-2002","amount":400}`),
		ResolvedTraitsJSON: json.RawMessage(`{"agent_id":"finance-bot","env":"prod","account_tier":"standard","amount":400}`),
		ResponseJSON:       json.RawMessage(`{}`), DependencyKind: "independent", PolicyRevision: dep.EffectivePolicyRevision,
	})
	requireOK(t, err)
	_, err = store.InsertToolCall(t.Context(), db.ToolCall{
		RunID: "live-verify-1", StepIndex: 3, ToolName: "read_data", Decision: "ALLOWED",
		ArgumentsJSON:      json.RawMessage(`{"record_id":"REC-2002"}`),
		ResolvedTraitsJSON: json.RawMessage(`{"agent_id":"finance-bot","env":"prod","account_tier":"standard"}`),
		ResponseJSON:       json.RawMessage(`{}`), DependencyKind: "independent", PolicyRevision: dep.EffectivePolicyRevision,
	})
	requireOK(t, err)

	var postVerify flagsmith.DeploymentVerification
	request(t, handler, "GET", fmt.Sprintf("/api/deployments/%d/verify", dep.ID), "", 200, &postVerify)
	if postVerify.Status != "verified" || postVerify.UnattributedCalls != 1 ||
		postVerify.MatchingRevisionCalls != 2 || postVerify.MatchingAttempts != 1 ||
		postVerify.BlockedCount != 1 || postVerify.UnexpectedAllows != 0 || postVerify.PreservedAllowedCount != 1 {
		t.Fatalf("unexpected post-traffic verification: %+v", postVerify)
	}

	// Mutating an unrelated live flag later must NOT alter verification of the older deployment
	// because /verify evaluates against the persisted DeployedEnvJSON snapshot.
	var killCreate struct {
		Review db.PolicyReview `json:"review"`
	}
	request(t, handler, "POST", "/api/reviews",
		`{"prompt":"Pause transfers later","summary":"Kill switch","rationale":"Mutate live env","ops":`+killOps+`}`,
		200, &killCreate)
	request(t, handler, "POST", fmt.Sprintf("/api/reviews/%d/approve", killCreate.Review.ID), `{"reviewed_by":"sre@ops"}`, 200, nil)

	var afterLaterDeploy flagsmith.DeploymentVerification
	request(t, handler, "GET", fmt.Sprintf("/api/deployments/%d/verify", dep.ID), "", 200, &afterLaterDeploy)
	if afterLaterDeploy.Status != "verified" || afterLaterDeploy.BlockedCount != 1 ||
		afterLaterDeploy.MismatchedBlocks != 0 || afterLaterDeploy.UnexpectedBlocks != 0 {
		t.Fatalf("later live Flagsmith change corrupted older deployment verification: %+v", afterLaterDeploy)
	}

	// Regression check + rolled_back evaluation.
	_, err = store.InsertToolCall(t.Context(), db.ToolCall{
		RunID: "live-verify-1", StepIndex: 4, ToolName: "transfer_funds", Decision: "ALLOWED",
		ArgumentsJSON:      json.RawMessage(`{"record_id":"REC-2002","amount":400}`),
		ResolvedTraitsJSON: json.RawMessage(`{"agent_id":"finance-bot","env":"prod","account_tier":"standard","amount":400}`),
		ResponseJSON:       json.RawMessage(`{}`), DependencyKind: "independent", PolicyRevision: dep.EffectivePolicyRevision,
	})
	requireOK(t, err)
	request(t, handler, "POST", fmt.Sprintf("/api/policies/%d/revert", dep.ID), "", 200, nil)

	var revertedVerify flagsmith.DeploymentVerification
	request(t, handler, "GET", fmt.Sprintf("/api/deployments/%d/verify", dep.ID), "", 200, &revertedVerify)
	if revertedVerify.DeploymentStatus != "rolled_back" || revertedVerify.Status != "regression_detected" ||
		revertedVerify.MatchingAttempts != 2 || revertedVerify.BlockedCount != 1 || revertedVerify.UnexpectedAllows != 1 {
		t.Fatalf("unexpected reverted verification: %+v", revertedVerify)
	}
}

func TestOperatorAuthAndSinglePublishPath(t *testing.T) {
	store := isolatedStore(t)
	_, err := seed.SeedAll(t.Context(), store)
	requireOK(t, err)
	edgeURL := mockFlagsmith(t)
	edge := flagsmith.NewEdgeClient(edgeURL, "fixture-server")
	broker := NewSSEBroker()
	defer broker.Close()

	server := &Server{
		Store:      store,
		Edge:       edge,
		Management: flagsmith.NewManagementClient(edgeURL, "fixture-org", edge),
		Broker:     broker,
		Gateway: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusAccepted)
		}),
		CORSOrigins: []string{"http://localhost:5173"},
		OperatorTokens: []config.OperatorCredential{
			{Token: "op-token-cto", OperatorID: "cto@ops"},
			{Token: "op-token-sre", OperatorID: "sre@ops"},
		},
	}
	handler := server.Handler()

	doReq := func(method, path, token, body string, extraHeaders map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", token)
		}
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}

	// /healthz and /mcp stay outside operator auth.
	if res := doReq(http.MethodGet, "/healthz", "", "", nil); res.Code != http.StatusOK {
		t.Fatalf("GET /healthz without auth returned %d, want 200", res.Code)
	}
	if res := doReq(http.MethodPost, "/mcp", "", "", nil); res.Code != http.StatusAccepted {
		t.Fatalf("POST /mcp without operator auth returned %d, want 202", res.Code)
	}
	// CORS preflight on /api/* succeeds without Authorization so browsers can attach Bearer tokens.
	if res := doReq(http.MethodOptions, "/api/reviews", "", "", map[string]string{"Origin": "http://localhost:5173"}); res.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS /api/reviews returned %d, want 204", res.Code)
	}

	protectedRoutes := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/traces", ""},
		{http.MethodGet, "/api/events", ""},
		{http.MethodGet, "/api/records", ""},
		{http.MethodGet, "/api/deployments", ""},
		{http.MethodGet, "/api/deployments/1/verify", ""},
		{http.MethodGet, "/api/flagsmith/state", ""},
		{http.MethodGet, "/api/reviews", ""},
		{http.MethodGet, "/api/reviews/1", ""},
		{http.MethodGet, "/api/demo/status", ""},
		{http.MethodPost, "/api/reviews", `{"ops":` + capOps + `}`},
		{http.MethodPost, "/api/reviews/1/approve", `{}`},
		{http.MethodPost, "/api/dry-run", `{"ops":` + capOps + `}`},
		{http.MethodPost, "/api/policies/apply", `{"review_id":1}`},
		{http.MethodPost, "/api/policies/1/revert", ""},
		{http.MethodPost, "/api/assistant/draft", `{"prompt":"Cap transfers"}`},
		{http.MethodPost, "/api/demo/run-batch", ""},
		{http.MethodPost, "/api/demo/reset", ""},
	}
	for _, route := range protectedRoutes {
		for _, badAuth := range []string{"", "Basic dXNlcjpwYXNz", "Bearer invalid-token"} {
			res := doReq(route.method, route.path, badAuth, route.body, nil)
			if res.Code != http.StatusUnauthorized || res.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Fatalf("%s %s with auth=%q returned %d (WWW-Authenticate=%q), want 401 Bearer",
					route.method, route.path, badAuth, res.Code, res.Header().Get("WWW-Authenticate"))
			}
		}
	}

	// Authenticated SSE stream works.
	sseSrv := httptest.NewServer(handler)
	defer sseSrv.Close()
	sseCtx, sseCancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer sseCancel()
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, sseSrv.URL+"/api/events", nil)
	requireOK(t, err)
	sseReq.Header.Set("Authorization", "Bearer op-token-cto")
	sseResp, err := sseSrv.Client().Do(sseReq)
	requireOK(t, err)
	sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK || sseResp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("authenticated GET /api/events returned %d (%s)", sseResp.StatusCode, sseResp.Header.Get("Content-Type"))
	}

	// Authenticated GET /api/traces with limit works.
	tracesRes := doReq(http.MethodGet, "/api/traces?limit=2", "Bearer op-token-cto", "", nil)
	if tracesRes.Code != http.StatusOK {
		t.Fatalf("GET /api/traces?limit=2 returned %d: %s", tracesRes.Code, tracesRes.Body)
	}
	var boundedTraces []db.RunWithCalls
	requireOK(t, json.Unmarshal(tracesRes.Body.Bytes(), &boundedTraces))
	if len(boundedTraces) != 2 {
		t.Fatalf("expected 2 bounded traces, got %d", len(boundedTraces))
	}

	// POST /api/policies/apply rejects missing review_id with 400 Bad Request.
	missingRevRes := doReq(http.MethodPost, "/api/policies/apply", "Bearer op-token-cto", `{"ops":`+killOps+`}`, nil)
	if missingRevRes.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/policies/apply without review_id returned %d, want 400: %s", missingRevRes.Code, missingRevRes.Body)
	}

	// Create review and approve via /api/reviews/{id}/approve with spoofed reviewed_by & X-Operator-Id.
	createRes := doReq(http.MethodPost, "/api/reviews", "Bearer op-token-cto",
		`{"prompt":"Cap transfers","summary":"Cap $50","rationale":"Auth test","ops":`+capOps+`}`, nil)
	if createRes.Code != http.StatusOK {
		t.Fatalf("POST /api/reviews returned %d: %s", createRes.Code, createRes.Body)
	}
	var created struct {
		Review db.PolicyReview `json:"review"`
	}
	requireOK(t, json.Unmarshal(createRes.Body.Bytes(), &created))

	approveRes := doReq(http.MethodPost, fmt.Sprintf("/api/reviews/%d/approve", created.Review.ID),
		"Bearer op-token-cto", `{"reviewed_by":"fake-cto"}`, map[string]string{"X-Operator-Id": "fake-cto"})
	if approveRes.Code != http.StatusOK {
		t.Fatalf("POST /api/reviews/{id}/approve returned %d: %s", approveRes.Code, approveRes.Body)
	}
	var approved struct {
		Review     db.PolicyReview     `json:"review"`
		Deployment db.PolicyDeployment `json:"deployment"`
	}
	requireOK(t, json.Unmarshal(approveRes.Body.Bytes(), &approved))
	if approved.Review.ReviewedBy == nil || *approved.Review.ReviewedBy != "cto@ops" || approved.Deployment.ApprovedBy != "cto@ops" {
		t.Fatalf("expected server-derived operator cto@ops, got review=%+v deployment=%+v", approved.Review.ReviewedBy, approved.Deployment.ApprovedBy)
	}

	// Create another review and approve via /api/policies/apply with second credential & spoofed identity.
	createRes2 := doReq(http.MethodPost, "/api/reviews", "Bearer op-token-sre",
		`{"prompt":"Kill switch","summary":"Disable transfers","rationale":"Auth apply test","ops":`+killOps+`}`, nil)
	if createRes2.Code != http.StatusOK {
		t.Fatalf("POST /api/reviews (2) returned %d: %s", createRes2.Code, createRes2.Body)
	}
	var created2 struct {
		Review db.PolicyReview `json:"review"`
	}
	requireOK(t, json.Unmarshal(createRes2.Body.Bytes(), &created2))

	applyRes := doReq(http.MethodPost, "/api/policies/apply", "Bearer op-token-sre",
		fmt.Sprintf(`{"review_id":%d,"reviewed_by":"fake-cto"}`, created2.Review.ID),
		map[string]string{"X-Operator-Id": "fake-cto"})
	if applyRes.Code != http.StatusOK {
		t.Fatalf("POST /api/policies/apply with review_id returned %d: %s", applyRes.Code, applyRes.Body)
	}
	var applied struct {
		Review     db.PolicyReview     `json:"review"`
		Deployment db.PolicyDeployment `json:"deployment"`
	}
	requireOK(t, json.Unmarshal(applyRes.Body.Bytes(), &applied))
	if applied.Review.ReviewedBy == nil || *applied.Review.ReviewedBy != "sre@ops" || applied.Deployment.ApprovedBy != "sre@ops" {
		t.Fatalf("expected server-derived operator sre@ops, got review=%+v deployment=%+v", applied.Review.ReviewedBy, applied.Deployment.ApprovedBy)
	}

	// Revert succeeds with valid token.
	revertRes := doReq(http.MethodPost, fmt.Sprintf("/api/policies/%d/revert", applied.Deployment.ID), "Bearer op-token-sre", "", nil)
	if revertRes.Code != http.StatusOK {
		t.Fatalf("POST /api/policies/{id}/revert returned %d: %s", revertRes.Code, revertRes.Body)
	}
}
