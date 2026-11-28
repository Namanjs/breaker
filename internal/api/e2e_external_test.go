package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	flagsmithSDK "github.com/Flagsmith/flagsmith-go-client/v5"
	"github.com/Namanjs/breaker/internal/config"
	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
	"github.com/Namanjs/breaker/internal/mcp"
	"github.com/kballard/go-shellquote"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type callHeadersKey struct{}

func withCallHeaders(ctx context.Context, headers http.Header) context.Context {
	return context.WithValue(ctx, callHeadersKey{}, headers)
}

type bearerHeaderTransport struct {
	token string
}

func (t bearerHeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	if t.token != "" {
		cloned.Header.Set("Authorization", "Bearer "+t.token)
	}
	if extra, ok := req.Context().Value(callHeadersKey{}).(http.Header); ok {
		for key, values := range extra {
			cloned.Header.Del(key)
			for _, value := range values {
				cloned.Header.Add(key, value)
			}
		}
	}
	return http.DefaultTransport.RoundTrip(cloned)
}

type externalLogEntry struct {
	Server    string         `json:"server"`
	Tool      string         `json:"tool"`
	Args      map[string]any `json:"args"`
	Timestamp string         `json:"timestamp"`
}

type externalMockFlagsmith struct {
	server *httptest.Server
	mu     sync.Mutex
	raw    []byte
	rev    int
	writes int
}

func newExternalMockFlagsmith(t *testing.T) *externalMockFlagsmith {
	t.Helper()
	initialDoc := map[string]any{
		"id":         17,
		"name":       "Production",
		"api_key":    "fixture-environment-key",
		"updated_at": "2026-11-28T10:00:00Z",
		"project": map[string]any{
			"id":                  23,
			"name":                "Breaker-External-E2E",
			"hide_disabled_flags": false,
			"organisation": map[string]any{
				"id":                 1,
				"name":               "Breaker",
				"stop_serving_flags": false,
			},
			"segments": []any{},
		},
		"feature_states": []map[string]any{
			{
				"django_id":           101,
				"enabled":             true,
				"feature":             map[string]any{"id": 101, "name": "tool_purge_cache", "type": "STANDARD"},
				"feature_state_value": nil,
			},
			{
				"django_id":           102,
				"enabled":             false,
				"feature":             map[string]any{"id": 102, "name": "policy_purge_cache", "type": "STANDARD"},
				"feature_state_value": nil,
			},
			{
				"django_id":           103,
				"enabled":             true,
				"feature":             map[string]any{"id": 103, "name": "tool_read_cache_status", "type": "STANDARD"},
				"feature_state_value": nil,
			},
			{
				"django_id":           104,
				"enabled":             true,
				"feature":             map[string]any{"id": 104, "name": "tool_send_confirmation", "type": "STANDARD"},
				"feature_state_value": nil,
			},
			{
				"django_id":           105,
				"enabled":             true,
				"feature":             map[string]any{"id": 105, "name": "tool_post_incident_update", "type": "STANDARD"},
				"feature_state_value": nil,
			},
			{
				"django_id":           106,
				"enabled":             false,
				"feature":             map[string]any{"id": 106, "name": flagsmith.AutoApproveFlag, "type": "STANDARD"},
				"feature_state_value": nil,
			},
		},
		"identity_overrides": []any{},
	}
	raw, err := json.Marshal(initialDoc)
	requireOK(t, err)

	m := &externalMockFlagsmith{raw: raw, rev: 1}
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()

		var doc flagsmith.EnvironmentDocument
		if err := json.Unmarshal(m.raw, &doc); err != nil {
			t.Errorf("invalid mock environment document: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if r.Method != http.MethodGet {
			m.writes++
		}

		featureNameByID := func(id int) string {
			for _, state := range doc.FeatureStates {
				if state.Feature.ID == id {
					return state.Feature.Name
				}
			}
			return ""
		}

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/environment-document/":
			_, _ = w.Write(m.raw)

		case r.Method == http.MethodPost && r.URL.Path == "/identities/":
			var identity flagsmithSDK.IdentityTraits
			if err := json.NewDecoder(r.Body).Decode(&identity); err != nil || !identity.Transient {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			traits := make(map[string]any, len(identity.Traits))
			for _, trait := range identity.Traits {
				traits[trait.TraitKey] = trait.TraitValue
			}
			offline, err := flagsmith.NewOfflineClient(m.raw)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			defer offline.Close(r.Context())
			result, err := flagsmith.EvaluateOffline(r.Context(), offline, identity.Identifier, traits)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			states := make([]flagsmith.FeatureState, 0, len(result.Flags))
			for name, flag := range result.Flags {
				states = append(states, flagsmith.FeatureState{
					Feature: flagsmith.Feature{Name: name},
					Enabled: flag.Enabled,
					Value:   flag.Value,
				})
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"flags":            states,
				"matched_segments": result.MatchedSegments,
			})

		case r.Method == http.MethodGet && r.URL.Path == "/projects/23/features/":
			features := make([]flagsmith.Feature, 0, len(doc.FeatureStates))
			for _, state := range doc.FeatureStates {
				features = append(features, state.Feature)
			}
			writeJSON(w, http.StatusOK, features)

		case r.Method == http.MethodGet && r.URL.Path == "/projects/23/segments/":
			writeJSON(w, http.StatusOK, doc.Summary().Segments)

		case r.Method == http.MethodGet && (r.URL.Path == "/environments/fixture-environment-key/featurestates/" || r.URL.Path == "/features/featurestates/"):
			states := make([]map[string]any, 0)
			for _, state := range doc.FeatureStates {
				if strconv.Itoa(state.Feature.ID) == r.URL.Query().Get("feature") {
					states = append(states, map[string]any{
						"id":                  state.Feature.ID,
						"feature":             state.Feature.ID,
						"environment":         doc.ID,
						"feature_segment":     0,
						"enabled":             state.Enabled,
						"feature_state_value": state.Value,
					})
				}
			}
			writeJSON(w, http.StatusOK, states)

		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/environments/fixture-environment-key/featurestates/"):
			trimmed := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/environments/fixture-environment-key/featurestates/"), "/")
			featID, err := strconv.Atoi(trimmed)
			if err != nil || featID <= 0 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			featName := featureNameByID(featID)
			if featName == "" {
				http.NotFound(w, r)
				return
			}
			var update struct {
				Enabled bool    `json:"enabled"`
				Value   *string `json:"feature_state_value"`
			}
			if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if err := m.patchFeatureLocked(featName, update.Enabled, update.Value); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)

		default:
			t.Errorf("unexpected Flagsmith mock route: %s %s", r.Method, r.URL.String())
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(m.server.Close)
	return m
}

func (m *externalMockFlagsmith) URL() string {
	return m.server.URL
}

func (m *externalMockFlagsmith) writeCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.writes
}

func (m *externalMockFlagsmith) flagState(t *testing.T, featureName string) flagsmith.FlagEval {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	var doc flagsmith.EnvironmentDocument
	requireOK(t, json.Unmarshal(m.raw, &doc))
	return doc.Summary().Flags[featureName]
}

func (m *externalMockFlagsmith) setFlag(t *testing.T, featureName string, enabled bool, value *string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	requireOK(t, m.patchFeatureLocked(featureName, enabled, value))
}

func (m *externalMockFlagsmith) patchFeatureLocked(featureName string, enabled bool, value *string) error {
	var docMap map[string]any
	if err := json.Unmarshal(m.raw, &docMap); err != nil {
		return err
	}
	states, _ := docMap["feature_states"].([]any)
	found := false
	for _, entry := range states {
		state, _ := entry.(map[string]any)
		feature, _ := state["feature"].(map[string]any)
		if feature["name"] == featureName {
			state["enabled"] = enabled
			if value == nil {
				state["feature_state_value"] = nil
			} else {
				state["feature_state_value"] = *value
			}
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("mock Flagsmith feature %q not found", featureName)
	}
	m.rev++
	docMap["updated_at"] = fmt.Sprintf("2026-11-28T10:%02d:00Z", m.rev)
	updated, err := json.Marshal(docMap)
	if err != nil {
		return err
	}
	m.raw = updated
	return nil
}

func buildExternalBinary(t *testing.T, pkgPath, outputPath string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", outputPath, pkgPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build %s failed: %v\n%s", pkgPath, err, string(out))
	}
}

func connectAuthenticatedMCPClient(t *testing.T, ctx context.Context, endpoint, token string, changed chan struct{}) *sdk.ClientSession {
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
	client := sdk.NewClient(&sdk.Implementation{Name: "e2e-ops-client", Version: "1.0.0"}, &opts)
	transport := &sdk.StreamableClientTransport{
		Endpoint:   endpoint,
		HTTPClient: &http.Client{Transport: bearerHeaderTransport{token: token}},
		MaxRetries: -1,
	}
	session, err := client.Connect(ctx, transport, nil)
	requireOK(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func callMCPWithHeaders(t *testing.T, ctx context.Context, session *sdk.ClientSession, headers http.Header, toolName string, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	res, err := session.CallTool(withCallHeaders(ctx, headers), &sdk.CallToolParams{
		Name:      toolName,
		Arguments: args,
	})
	requireOK(t, err)
	return res
}

func readJSONLLog(t *testing.T, path string) []externalLogEntry {
	t.Helper()
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	requireOK(t, err)
	defer f.Close()

	var entries []externalLogEntry
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var entry externalLogEntry
		requireOK(t, json.Unmarshal([]byte(line), &entry))
		entries = append(entries, entry)
	}
	requireOK(t, scanner.Err())
	return entries
}

func httpJSONRequest(t *testing.T, client *http.Client, method, url, body string, wantStatus int, out any) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, url, reader)
	requireOK(t, err)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	requireOK(t, err)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	requireOK(t, err)
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s returned %d, want %d: %s", method, url, resp.StatusCode, wantStatus, string(raw))
	}
	if out != nil {
		requireOK(t, json.Unmarshal(raw, out))
	}
}

func TestPredictionVsRealityTwoExternalUpstreams(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	store := isolatedStore(t)
	tmpDir := t.TempDir()
	infraBin := filepath.Join(tmpDir, "example-infra-mcp")
	notifyBin := filepath.Join(tmpDir, "example-notify-mcp")
	buildExternalBinary(t, "../../cmd/example-infra-mcp", infraBin)
	buildExternalBinary(t, "../../cmd/example-notify-mcp", notifyBin)

	infraLog := filepath.Join(tmpDir, "infra.jsonl")
	notifyLog := filepath.Join(tmpDir, "notify.jsonl")

	mockFS := newExternalMockFlagsmith(t)
	edge := flagsmith.NewEdgeClient(mockFS.URL(), "fixture-server")
	mgmt := flagsmith.NewManagementClient(mockFS.URL(), "fixture-org", edge)

	cfg := config.Config{
		Upstreams: []config.UpstreamSpec{
			{Name: "infra", Command: shellquote.Join(infraBin, "-log", infraLog)},
			{Name: "notify", Command: shellquote.Join(notifyBin, "-log", notifyLog)},
		},
		ClientTokens: []config.ClientCredential{
			{
				Token:       "ops-agent-token",
				AgentID:     "ops-agent",
				AllowedEnvs: []string{"staging", "prod"},
			},
		},
	}

	broker := NewSSEBroker()
	t.Cleanup(broker.Close)

	gateway, err := mcp.NewGateway(ctx, cfg, store, edge, mcp.HeaderAndArgResolver{}, broker.Publish)
	requireOK(t, err)
	t.Cleanup(func() { requireOK(t, gateway.Close()) })

	poller := mcp.NewPoller(gateway, 20*time.Millisecond)
	t.Cleanup(poller.Close)
	gateway.AttachPoller(poller)
	requireOK(t, poller.SyncNow(ctx))

	console := &Server{
		Store:      store,
		Edge:       edge,
		Management: mgmt,
		Broker:     broker,
		Gateway:    gateway.HTTPHandler(),
		Poller:     poller,
	}
	httpServer := httptest.NewServer(console.Handler())
	t.Cleanup(httpServer.Close)

	mcpEndpoint := httpServer.URL + "/mcp"
	apiClient := httpServer.Client()

	outerT := t
	var clientA *sdk.ClientSession
	changedA := make(chan struct{}, 8)

	// Phase 1: Trust Boundary & Authenticated Multi-Upstream Baseline Run.
	t.Run("phase1_trust_boundary_and_baseline_run", func(t *testing.T) {
		for _, auth := range []string{"", "Bearer invalid-token"} {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, mcpEndpoint, bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			requireOK(t, err)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if auth != "" {
				req.Header.Set("Authorization", auth)
			}
			resp, err := apiClient.Do(req)
			requireOK(t, err)
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("unauthenticated MCP call (auth=%q) returned %d, want 401", auth, resp.StatusCode)
			}
		}

		clientA = connectAuthenticatedMCPClient(outerT, ctx, mcpEndpoint, "ops-agent-token", changedA)

		toolsRes, err := clientA.ListTools(ctx, nil)
		requireOK(t, err)
		gotTools := make([]string, 0, len(toolsRes.Tools))
		for _, tool := range toolsRes.Tools {
			gotTools = append(gotTools, tool.Name)
		}
		slices.Sort(gotTools)
		wantTools := []string{"post_incident_update", "purge_cache", "read_cache_status", "send_confirmation"}
		if !slices.Equal(gotTools, wantTools) {
			t.Fatalf("tools/list = %v, want %v", gotTools, wantTools)
		}

		// Step #1: purge_cache (prod, independent) -> ALLOWED
		step1 := callMCPWithHeaders(t, ctx, clientA, http.Header{
			"X-Run-Id":          {"ops-run-baseline-1"},
			"X-Dependency-Kind": {"independent"},
		}, "purge_cache", map[string]any{
			"cluster": "checkout-cache",
			"env":     "prod",
			"reason":  "stale prices",
		})
		if step1.IsError {
			t.Fatalf("baseline step 1 purge_cache failed unexpectedly: %+v", step1)
		}

		// Step #2: send_confirmation (dependent on #1) -> ALLOWED
		step2 := callMCPWithHeaders(t, ctx, clientA, http.Header{
			"X-Run-Id":          {"ops-run-baseline-1"},
			"X-Dependency-Kind": {"dependent"},
			"X-Depends-On-Step": {"1"},
		}, "send_confirmation", map[string]any{
			"channel": "#ops",
			"ref_id":  "purge-1",
			"message": "Prod cache purged",
		})
		if step2.IsError {
			t.Fatalf("baseline step 2 send_confirmation failed unexpectedly: %+v", step2)
		}

		// Step #3: post_incident_update (independent) -> ALLOWED
		step3 := callMCPWithHeaders(t, ctx, clientA, http.Header{
			"X-Run-Id":          {"ops-run-baseline-1"},
			"X-Dependency-Kind": {"independent"},
		}, "post_incident_update", map[string]any{
			"channel":     "#incidents",
			"incident_id": "INC-42",
			"message":     "Investigating latency spike",
		})
		if step3.IsError {
			t.Fatalf("baseline step 3 post_incident_update failed unexpectedly: %+v", step3)
		}

		// Step #4: read_cache_status (no dependency headers -> stored as unknown) -> ALLOWED
		step4 := callMCPWithHeaders(t, ctx, clientA, http.Header{
			"X-Run-Id": {"ops-run-baseline-1"},
		}, "read_cache_status", map[string]any{
			"cluster": "checkout-cache",
			"env":     "prod",
		})
		if step4.IsError {
			t.Fatalf("baseline step 4 read_cache_status failed unexpectedly: %+v", step4)
		}

		// Separate staging run -> ALLOWED
		stagingRes := callMCPWithHeaders(t, ctx, clientA, http.Header{
			"X-Run-Id":          {"ops-run-staging-1"},
			"X-Dependency-Kind": {"independent"},
		}, "purge_cache", map[string]any{
			"cluster": "checkout-cache",
			"env":     "staging",
		})
		if stagingRes.IsError {
			t.Fatalf("baseline staging purge_cache failed unexpectedly: %+v", stagingRes)
		}

		infraEntries := readJSONLLog(t, infraLog)
		if len(infraEntries) != 3 {
			t.Fatalf("expected 3 baseline infra.jsonl entries, got %d: %+v", len(infraEntries), infraEntries)
		}
		if infraEntries[0].Tool != "purge_cache" || infraEntries[0].Args["env"] != "prod" ||
			infraEntries[1].Tool != "read_cache_status" || infraEntries[1].Args["env"] != "prod" ||
			infraEntries[2].Tool != "purge_cache" || infraEntries[2].Args["env"] != "staging" {
			t.Fatalf("unexpected baseline infra.jsonl entries: %+v", infraEntries)
		}

		notifyEntries := readJSONLLog(t, notifyLog)
		if len(notifyEntries) != 2 {
			t.Fatalf("expected 2 baseline notify.jsonl entries, got %d: %+v", len(notifyEntries), notifyEntries)
		}
		if notifyEntries[0].Tool != "send_confirmation" || notifyEntries[0].Args["ref_id"] != "purge-1" ||
			notifyEntries[1].Tool != "post_incident_update" || notifyEntries[1].Args["incident_id"] != "INC-42" {
			t.Fatalf("unexpected baseline notify.jsonl entries: %+v", notifyEntries)
		}

		runs, err := store.ListRunsWithCalls(ctx, "live")
		requireOK(t, err)
		var baselineRun *db.RunWithCalls
		for i := range runs {
			if runs[i].RunID == "ops-run-baseline-1" {
				baselineRun = &runs[i]
				break
			}
		}
		if baselineRun == nil || baselineRun.AgentID != "ops-agent" || len(baselineRun.Calls) != 4 {
			t.Fatalf("unexpected baseline run trace: %+v", baselineRun)
		}
		if baselineRun.Calls[3].DependencyKind != "unknown" {
			t.Fatalf("expected step 4 dependency_kind=unknown, got %q", baselineRun.Calls[3].DependencyKind)
		}
	})

	// Phase 2: Honest Replay (Separate Policy Decision vs. Workflow Prediction).
	var review1 db.PolicyReview
	t.Run("phase2_honest_replay_review_creation", func(t *testing.T) {
		body := `{
			"prompt": "Block prod cache purges",
			"summary": "Require manual SRE approval for prod cache purges",
			"rationale": "Prevent unapproved prod cache purges while preserving staging purges and independent updates",
			"ops": [{
				"type": "set_environment_default",
				"feature_name": "policy_purge_cache",
				"enabled": true,
				"remote_config": {
					"blocked_envs": ["prod"],
					"fallback_message": "Prod cache purges require manual SRE approval."
				}
			}]
		}`
		var resp struct {
			Review db.PolicyReview        `json:"review"`
			DryRun flagsmith.DryRunReport `json:"dry_run"`
		}
		httpJSONRequest(t, apiClient, http.MethodPost, httpServer.URL+"/api/reviews", body, http.StatusOK, &resp)
		review1 = resp.Review
		if review1.ID == 0 || review1.Status != "pending" || len(review1.ReviewedCallIDs) != 5 {
			t.Fatalf("unexpected created review: %+v", review1)
		}

		report := resp.DryRun
		if report.BlockedCount != 1 || report.CancelledFollowupsCount != 1 ||
			report.UnknownFollowupsCount != 1 || report.PreservedCount != 2 || report.TotalCalls != 5 {
			t.Fatalf("unexpected DryRunReport counts: %+v", report)
		}

		type stepKey struct {
			runID string
			step  int
		}
		byStep := make(map[stepKey]flagsmith.DryRunItem, len(report.Items))
		for _, item := range report.Items {
			byStep[stepKey{item.RunID, item.StepIndex}] = item
		}

		step1 := byStep[stepKey{"ops-run-baseline-1", 1}]
		if step1.ToolName != "purge_cache" || step1.PolicyDecision != "BLOCKED_REMOTE_CONFIG" || step1.WorkflowPrediction != "BLOCKED_BY_POLICY" {
			t.Fatalf("step 1 replay mismatch: %+v", step1)
		}

		step2 := byStep[stepKey{"ops-run-baseline-1", 2}]
		if step2.ToolName != "send_confirmation" || step2.PolicyDecision != "ALLOWED" ||
			step2.WorkflowPrediction != "CANCELLED_BY_DEPENDENCY" ||
			step2.CancelledByStep == nil || *step2.CancelledByStep != 1 {
			t.Fatalf("step 2 replay mismatch: %+v", step2)
		}

		step3 := byStep[stepKey{"ops-run-baseline-1", 3}]
		if step3.ToolName != "post_incident_update" || step3.PolicyDecision != "ALLOWED" || step3.WorkflowPrediction != "WOULD_RUN" {
			t.Fatalf("step 3 replay mismatch: %+v", step3)
		}

		step4 := byStep[stepKey{"ops-run-baseline-1", 4}]
		if step4.ToolName != "read_cache_status" || step4.PolicyDecision != "ALLOWED" || step4.WorkflowPrediction != "UNKNOWN_AFTER_BLOCK" {
			t.Fatalf("step 4 replay mismatch: %+v", step4)
		}

		stagingStep := byStep[stepKey{"ops-run-staging-1", 1}]
		if stagingStep.ToolName != "purge_cache" || stagingStep.PolicyDecision != "ALLOWED" || stagingStep.WorkflowPrediction != "WOULD_RUN" {
			t.Fatalf("staging replay mismatch: %+v", stagingStep)
		}
	})

	// Phase 3: Mid-Review Drift Rejection & Fresh Re-Approval.
	t.Run("phase3_mid_review_drift_and_fresh_approval", func(t *testing.T) {
		// Mutate an unrelated Flagsmith flag while review1 is pending.
		mockFS.setFlag(t, flagsmith.AutoApproveFlag, true, nil)
		writesBefore := mockFS.writeCount()

		var driftResp reviewDriftResponse
		httpJSONRequest(t, apiClient, http.MethodPost, fmt.Sprintf("%s/api/reviews/%d/approve", httpServer.URL, review1.ID),
			`{"reviewed_by":"sre-lead@ops"}`, http.StatusConflict, &driftResp)

		if driftResp.Code != "REVIEW_DRIFTED" ||
			driftResp.SupersededReviewID == nil || *driftResp.SupersededReviewID != review1.ID ||
			driftResp.FreshReview == nil || driftResp.FreshReview.ID == review1.ID ||
			driftResp.FreshReview.Status != "pending" {
			t.Fatalf("unexpected drift response: %+v", driftResp)
		}
		if mockFS.writeCount() != writesBefore {
			t.Fatalf("expected 0 Flagsmith writes on drift rejection, got %d", mockFS.writeCount()-writesBefore)
		}
		if policyState := mockFS.flagState(t, "policy_purge_cache"); policyState.Enabled {
			t.Fatalf("policy_purge_cache was mutated despite drift rejection: %+v", policyState)
		}

		freshReview := *driftResp.FreshReview
		var approvedResp struct {
			Review      db.PolicyReview        `json:"review"`
			Deployment  db.PolicyDeployment    `json:"deployment"`
			ApplyResult flagsmith.ApplyResult  `json:"apply_result"`
			DryRun      flagsmith.DryRunReport `json:"dry_run"`
		}
		httpJSONRequest(t, apiClient, http.MethodPost, fmt.Sprintf("%s/api/reviews/%d/approve", httpServer.URL, freshReview.ID),
			`{"reviewed_by":"sre-lead@ops"}`, http.StatusOK, &approvedResp)

		if approvedResp.Review.Status != "approved" ||
			approvedResp.Review.ReviewedBy == nil || *approvedResp.Review.ReviewedBy != "sre-lead@ops" ||
			approvedResp.Deployment.ReviewID == nil || *approvedResp.Deployment.ReviewID != freshReview.ID ||
			!approvedResp.ApplyResult.Synced {
			t.Fatalf("unexpected fresh approval response: %+v", approvedResp)
		}
		if policyState := mockFS.flagState(t, "policy_purge_cache"); !policyState.Enabled {
			t.Fatalf("policy_purge_cache should be enabled after approval: %+v", policyState)
		}
	})

	// Phase 4: Verify Prediction Against Reality Using External Upstream JSONL Logs.
	t.Run("phase4_verify_prediction_against_reality_jsonl", func(t *testing.T) {
		infraBefore := len(readJSONLLog(t, infraLog))
		notifyBefore := len(readJSONLLog(t, notifyLog))

		// Attempt prod purge_cache -> blocked by Flagsmith remote config.
		blockedProd := callMCPWithHeaders(t, ctx, clientA, http.Header{
			"X-Run-Id":          {"ops-run-after-publish-1"},
			"X-Dependency-Kind": {"independent"},
		}, "purge_cache", map[string]any{
			"cluster": "checkout-cache",
			"env":     "prod",
			"reason":  "stale prices",
		})
		if !blockedProd.IsError {
			t.Fatalf("expected prod purge_cache to be blocked after publish, got: %+v", blockedProd)
		}
		blockedBody, ok := blockedProd.StructuredContent.(map[string]any)
		if !ok || blockedBody["decision"] != "BLOCKED_REMOTE_CONFIG" || blockedBody["blocked_env"] != "prod" ||
			blockedBody["flag"] != "policy_purge_cache" {
			t.Fatalf("unexpected prod block body: %+v", blockedProd.StructuredContent)
		}

		// Dependent send_confirmation is skipped by the agent because purge_cache was blocked;
		// independent post_incident_update still executes and is ALLOWED.
		updateRes := callMCPWithHeaders(t, ctx, clientA, http.Header{
			"X-Run-Id":          {"ops-run-after-publish-1"},
			"X-Dependency-Kind": {"independent"},
		}, "post_incident_update", map[string]any{
			"channel":     "#incidents",
			"incident_id": "INC-42",
			"message":     "Cache purge blocked; continuing investigation",
		})
		if updateRes.IsError {
			t.Fatalf("expected independent post_incident_update to succeed, got: %+v", updateRes)
		}

		// Staging purge_cache still executes and is ALLOWED.
		stagingRes := callMCPWithHeaders(t, ctx, clientA, http.Header{
			"X-Run-Id":          {"ops-run-after-publish-1"},
			"X-Dependency-Kind": {"independent"},
		}, "purge_cache", map[string]any{
			"cluster": "checkout-cache",
			"env":     "staging",
		})
		if stagingRes.IsError {
			t.Fatalf("expected staging purge_cache to succeed, got: %+v", stagingRes)
		}

		infraNew := readJSONLLog(t, infraLog)[infraBefore:]
		notifyNew := readJSONLLog(t, notifyLog)[notifyBefore:]

		prodPurges, stagingPurges := 0, 0
		for _, entry := range infraNew {
			if entry.Tool == "purge_cache" {
				switch entry.Args["env"] {
				case "prod":
					prodPurges++
				case "staging":
					stagingPurges++
				}
			}
		}
		if prodPurges != 0 {
			t.Fatalf("expected 0 new prod purge_cache entries in infra.jsonl, got %d: %+v", prodPurges, infraNew)
		}
		if stagingPurges != 1 {
			t.Fatalf("expected 1 new staging purge_cache entry in infra.jsonl, got %d: %+v", stagingPurges, infraNew)
		}

		incidentUpdates, confirmations := 0, 0
		for _, entry := range notifyNew {
			switch entry.Tool {
			case "post_incident_update":
				incidentUpdates++
			case "send_confirmation":
				confirmations++
			}
		}
		if incidentUpdates != 1 {
			t.Fatalf("expected 1 new post_incident_update entry in notify.jsonl, got %d: %+v", incidentUpdates, notifyNew)
		}
		if confirmations != 0 {
			t.Fatalf("expected 0 new send_confirmation entries in notify.jsonl, got %d: %+v", confirmations, notifyNew)
		}
	})

	// Phase 5: Live Kill-Switch Revocation Across Two Ordinary Connected MCP Clients.
	t.Run("phase5_live_kill_switch_revocation_two_clients", func(t *testing.T) {
		changedB := make(chan struct{}, 8)
		clientB := connectAuthenticatedMCPClient(t, ctx, mcpEndpoint, "ops-agent-token", changedB)

		// Drain any prior list_changed notifications before toggling the kill switch.
		for _, ch := range []chan struct{}{changedA, changedB} {
		drain:
			for {
				select {
				case <-ch:
				default:
					break drain
				}
			}
		}

		// Flip tool_post_incident_update OFF directly in mock Flagsmith; session-scoped polling propagates it.
		mockFS.setFlag(t, "tool_post_incident_update", false, nil)

		for name, ch := range map[string]chan struct{}{"clientA": changedA, "clientB": changedB} {
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s did not receive automatic tools/list_changed notification", name)
			}
		}

		for name, session := range map[string]*sdk.ClientSession{"clientA": clientA, "clientB": clientB} {
			toolsRes, err := session.ListTools(ctx, nil)
			requireOK(t, err)
			for _, tool := range toolsRes.Tools {
				if tool.Name == "post_incident_update" {
					t.Fatalf("%s still sees post_incident_update in tools/list after kill switch", name)
				}
			}
			if len(toolsRes.Tools) != 3 {
				t.Fatalf("%s tools/list count = %d, want 3", name, len(toolsRes.Tools))
			}
		}

		notifyBeforeKill := len(readJSONLLog(t, notifyLog))

		staleRes := callMCPWithHeaders(t, ctx, clientB, http.Header{
			"X-Run-Id": {"ops-run-kill-switch-1"},
		}, "post_incident_update", map[string]any{
			"channel":     "#incidents",
			"incident_id": "INC-42",
			"message":     "Should be blocked by kill switch",
		})
		if !staleRes.IsError {
			t.Fatalf("expected stale post_incident_update call to fail with kill switch, got: %+v", staleRes)
		}
		staleBody, ok := staleRes.StructuredContent.(map[string]any)
		if !ok || staleBody["decision"] != "BLOCKED_KILL_SWITCH" || staleBody["flag"] != "tool_post_incident_update" {
			t.Fatalf("unexpected kill switch block body: %+v", staleRes.StructuredContent)
		}

		notifyAfterKill := readJSONLLog(t, notifyLog)
		if len(notifyAfterKill) != notifyBeforeKill {
			t.Fatalf("expected 0 new notify.jsonl entries after kill switch, got %d", len(notifyAfterKill)-notifyBeforeKill)
		}
	})
}
