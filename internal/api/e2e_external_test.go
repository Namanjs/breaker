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
			{
				"django_id":           107,
				"enabled":             false,
				"feature":             map[string]any{"id": 107, "name": "policy_post_incident_update", "type": "STANDARD"},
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
		OperatorTokens: []config.OperatorCredential{
			{Token: "sre-author-token", OperatorID: "sre-author@ops", Role: config.OperatorRoleAuthor},
			{Token: "sre-author-approver-token", OperatorID: "sre-author@ops", Role: config.OperatorRoleApprover},
			{Token: "sre-operator-token", OperatorID: "sre-lead@ops", Role: config.OperatorRoleApprover},
		},
		ToolCatalog: gateway.ToolCatalog,
	}
	httpServer := httptest.NewServer(console.Handler())
	t.Cleanup(httpServer.Close)

	mcpEndpoint := httpServer.URL + "/mcp"
	apiClient := httpServer.Client()
	authorClient := &http.Client{Transport: bearerHeaderTransport{token: "sre-author-token"}}
	samePersonApproverClient := &http.Client{Transport: bearerHeaderTransport{token: "sre-author-approver-token"}}
	operatorClient := &http.Client{Transport: bearerHeaderTransport{token: "sre-operator-token"}}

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

			apiReq, err := http.NewRequestWithContext(ctx, http.MethodGet, httpServer.URL+"/api/deployments/1/verify", nil)
			requireOK(t, err)
			if auth != "" {
				apiReq.Header.Set("Authorization", auth)
			}
			apiResp, err := apiClient.Do(apiReq)
			requireOK(t, err)
			apiResp.Body.Close()
			if apiResp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("unauthenticated operator API call (auth=%q) returned %d, want 401", auth, apiResp.StatusCode)
			}
		}

		var readOnlyFound bool
		for _, info := range gateway.ToolCatalog() {
			if info.Name == "read_cache_status" && info.ReadOnlyHint {
				readOnlyFound = true
			}
		}
		if !readOnlyFound {
			t.Fatal("expected gateway.ToolCatalog() to advertise read_cache_status with ReadOnlyHint=true")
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

		runs, err := store.ListRecentRunsWithCalls(ctx, "live", db.MaxReplayRuns)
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
		_, baselineDoc, err := edge.FetchEnvironmentDocument(ctx)
		requireOK(t, err)
		baselineRev := flagsmith.BaselineRevisionHash(baselineDoc)
		for _, c := range baselineRun.Calls {
			if c.PolicyRevision != baselineRev {
				t.Fatalf("expected baseline call %d PolicyRevision=%q, got %q", c.StepIndex, baselineRev, c.PolicyRevision)
			}
		}
	})

	// Phase 2: Honest Replay (Separate Policy Decision vs. Workflow Prediction).
	var review1 db.PolicyReview
	t.Run("phase2_honest_replay_review_creation", func(t *testing.T) {
		body := `{
			"prompt": "Block prod cache purges and restrict incident updates to #ops and #incidents",
			"summary": "Require manual SRE approval for prod cache purges and enforce incident channel allowlist",
			"rationale": "Prevent unapproved prod cache purges and off-channel incident posts while preserving staging purges, read_cache_status, and #incidents updates",
			"ops": [
				{
					"type": "set_environment_default",
					"feature_name": "policy_purge_cache",
					"enabled": true,
					"remote_config": {
						"blocked_envs": ["prod"],
						"fallback_message": "Prod cache purges require manual SRE approval."
					}
				},
				{
					"type": "set_environment_default",
					"feature_name": "policy_post_incident_update",
					"enabled": true,
					"remote_config": {
						"arg_rules": [{
							"field": "channel",
							"allowed_values": ["#ops", "#incidents"]
						}],
						"fallback_message": "Incident updates may only be posted to #ops or #incidents."
					}
				}
			]
		}`
		var resp struct {
			Review db.PolicyReview        `json:"review"`
			DryRun flagsmith.DryRunReport `json:"dry_run"`
		}
		httpJSONRequest(t, authorClient, http.MethodPost, httpServer.URL+"/api/reviews", body, http.StatusOK, &resp)
		review1 = resp.Review
		if review1.ID == 0 || review1.Status != "pending" || review1.ProposedBy != "sre-author@ops" || len(review1.ReviewedCallIDs) != 5 {
			t.Fatalf("unexpected created review: %+v", review1)
		}

		report := resp.DryRun
		if report.BlockedCount != 1 || report.CancelledFollowupsCount != 1 ||
			report.UnknownFollowupsCount != 1 || report.PreservedCount != 2 || report.TotalCalls != 5 {
			t.Fatalf("unexpected DryRunReport counts: %+v", report)
		}

		// Verify ReadOnlyHint from read_cache_status works cleanly with review guard evaluation.
		var reviewOps []flagsmith.PolicyOp
		requireOK(t, json.Unmarshal(review1.OpsJSON, &reviewOps))
		var readOnlyTools []string
		for _, info := range gateway.ToolCatalog() {
			if info.ReadOnlyHint {
				readOnlyTools = append(readOnlyTools, info.Name)
			}
		}
		checks := flagsmith.EvaluateReviewChecks(&report, reviewOps, nil, flagsmith.GuardOptions{
			ReadOnlyTools: readOnlyTools,
		})
		for _, check := range checks {
			if !check.Passed {
				t.Fatalf("unexpected review warning: %+v", check)
			}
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

	// Phase 3: Mid-Review Flagsmith Drift Rejection, Unrelated Live Traffic Tolerance, & Fresh Approval.
	var deployedPolicy db.PolicyDeployment
	t.Run("phase3_mid_review_drift_unrelated_traffic_and_fresh_approval", func(t *testing.T) {
		// Mutate an unrelated Flagsmith flag while review1 is pending -> 409 REVIEW_DRIFTED.
		mockFS.setFlag(t, flagsmith.AutoApproveFlag, true, nil)
		writesBefore := mockFS.writeCount()

		var driftResp reviewDriftResponse
		httpJSONRequest(t, operatorClient, http.MethodPost, fmt.Sprintf("%s/api/reviews/%d/approve", httpServer.URL, review1.ID),
			`{"reviewed_by":"spoofed-operator"}`, http.StatusConflict, &driftResp)

		if driftResp.Code != "REVIEW_DRIFTED" ||
			driftResp.SupersededReviewID == nil || *driftResp.SupersededReviewID != review1.ID ||
			driftResp.FreshReview == nil || driftResp.FreshReview.ID == review1.ID ||
			driftResp.FreshReview.Status != "pending" ||
			driftResp.FreshReview.ProposedBy != "sre-author@ops" {
			t.Fatalf("unexpected drift response: %+v", driftResp)
		}
		if mockFS.writeCount() != writesBefore {
			t.Fatalf("expected 0 Flagsmith writes on drift rejection, got %d", mockFS.writeCount()-writesBefore)
		}
		if policyState := mockFS.flagState(t, "policy_purge_cache"); policyState.Enabled {
			t.Fatalf("policy_purge_cache was mutated despite drift rejection: %+v", policyState)
		}

		// Sync gateway so unrelated live calls are stamped with the current Flagsmith revision.
		requireOK(t, poller.SyncNow(ctx))

		// Unrelated live traffic arrives while freshReview is pending (both a new live run
		// AND a new step on an existing reviewed run). Approval MUST still succeed!
		extraStep := callMCPWithHeaders(t, ctx, clientA, http.Header{
			"X-Run-Id": {"ops-run-baseline-1"},
		}, "read_cache_status", map[string]any{
			"cluster": "checkout-cache",
			"env":     "prod",
		})
		if extraStep.IsError {
			t.Fatalf("extra step on existing run failed unexpectedly: %+v", extraStep)
		}
		unrelatedRun := callMCPWithHeaders(t, ctx, clientA, http.Header{
			"X-Run-Id": {"ops-run-unrelated-1"},
		}, "read_cache_status", map[string]any{
			"cluster": "checkout-cache",
			"env":     "staging",
		})
		if unrelatedRun.IsError {
			t.Fatalf("new unrelated live run failed unexpectedly: %+v", unrelatedRun)
		}

		freshReview := *driftResp.FreshReview
		// Same person cannot self-approve the replacement review even with an approver token.
		httpJSONRequest(t, samePersonApproverClient, http.MethodPost, fmt.Sprintf("%s/api/reviews/%d/approve", httpServer.URL, freshReview.ID),
			`{}`, http.StatusForbidden, nil)

		var approvedResp struct {
			Review      db.PolicyReview        `json:"review"`
			Deployment  db.PolicyDeployment    `json:"deployment"`
			ApplyResult flagsmith.ApplyResult  `json:"apply_result"`
			DryRun      flagsmith.DryRunReport `json:"dry_run"`
		}
		httpJSONRequest(t, operatorClient, http.MethodPost, fmt.Sprintf("%s/api/reviews/%d/approve", httpServer.URL, freshReview.ID),
			`{"reviewed_by":"spoofed-operator"}`, http.StatusOK, &approvedResp)

		if approvedResp.Review.Status != "approved" ||
			approvedResp.Review.ProposedBy != "sre-author@ops" ||
			approvedResp.Review.ReviewedBy == nil || *approvedResp.Review.ReviewedBy != "sre-lead@ops" ||
			approvedResp.Deployment.ProposedBy != "sre-author@ops" ||
			approvedResp.Deployment.ApprovedBy != "sre-lead@ops" ||
			approvedResp.Deployment.ReviewID == nil || *approvedResp.Deployment.ReviewID != freshReview.ID ||
			approvedResp.Deployment.EffectivePolicyRevision == "" ||
			!approvedResp.ApplyResult.Synced {
			t.Fatalf("unexpected fresh approval response: %+v", approvedResp)
		}
		if policyState := mockFS.flagState(t, "policy_purge_cache"); !policyState.Enabled {
			t.Fatalf("policy_purge_cache should be enabled after approval: %+v", policyState)
		}
		if policyState := mockFS.flagState(t, "policy_post_incident_update"); !policyState.Enabled {
			t.Fatalf("policy_post_incident_update should be enabled after approval: %+v", policyState)
		}
		deployedPolicy = approvedResp.Deployment
	})

	// Phase 4: Deployment Verification (insufficient_evidence -> verified) & Disk JSONL Cross-Check.
	t.Run("phase4_verify_prediction_against_reality_and_deployment_verify", func(t *testing.T) {
		var preVerify flagsmith.DeploymentVerification
		httpJSONRequest(t, operatorClient, http.MethodGet,
			fmt.Sprintf("%s/api/deployments/%d/verify", httpServer.URL, deployedPolicy.ID),
			"", http.StatusOK, &preVerify)
		if preVerify.Status != "insufficient_evidence" || preVerify.MatchingAttempts != 0 ||
			preVerify.EffectivePolicyRevision != deployedPolicy.EffectivePolicyRevision {
			t.Fatalf("expected insufficient_evidence before post-deploy matching traffic, got: %+v", preVerify)
		}

		infraBefore := len(readJSONLLog(t, infraLog))
		notifyBefore := len(readJSONLLog(t, notifyLog))

		// 1. Attempt prod purge_cache -> blocked by Flagsmith remote config.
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

		// 2. Attempt post_incident_update on #general -> blocked by arg_rules.
		blockedChannel := callMCPWithHeaders(t, ctx, clientA, http.Header{
			"X-Run-Id":          {"ops-run-after-publish-1"},
			"X-Dependency-Kind": {"independent"},
		}, "post_incident_update", map[string]any{
			"channel":     "#general",
			"incident_id": "INC-42",
			"message":     "Should be blocked on #general",
		})
		if !blockedChannel.IsError {
			t.Fatalf("expected #general post_incident_update to be blocked by arg_rules, got: %+v", blockedChannel)
		}
		blockedChanBody, ok := blockedChannel.StructuredContent.(map[string]any)
		if !ok || blockedChanBody["decision"] != "BLOCKED_REMOTE_CONFIG" ||
			blockedChanBody["failed_arg_field"] != "channel" ||
			blockedChanBody["flag"] != "policy_post_incident_update" {
			t.Fatalf("unexpected channel arg_rules block body: %+v", blockedChannel.StructuredContent)
		}

		// 3. Independent post_incident_update on #incidents still executes and is ALLOWED.
		updateRes := callMCPWithHeaders(t, ctx, clientA, http.Header{
			"X-Run-Id":          {"ops-run-after-publish-1"},
			"X-Dependency-Kind": {"independent"},
		}, "post_incident_update", map[string]any{
			"channel":     "#incidents",
			"incident_id": "INC-42",
			"message":     "Cache purge blocked; continuing investigation",
		})
		if updateRes.IsError {
			t.Fatalf("expected independent post_incident_update on #incidents to succeed, got: %+v", updateRes)
		}

		// 4. Staging purge_cache still executes and is ALLOWED.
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

		// Verify DB calls are stamped with deployedPolicy.EffectivePolicyRevision.
		liveRuns, err := store.ListRecentRunsWithCalls(ctx, "live", db.MaxReplayRuns)
		requireOK(t, err)
		var postRun *db.RunWithCalls
		for i := range liveRuns {
			if liveRuns[i].RunID == "ops-run-after-publish-1" {
				postRun = &liveRuns[i]
				break
			}
		}
		if postRun == nil || len(postRun.Calls) != 4 {
			t.Fatalf("expected 4 calls in ops-run-after-publish-1, got %+v", postRun)
		}
		for _, c := range postRun.Calls {
			if c.PolicyRevision != deployedPolicy.EffectivePolicyRevision {
				t.Fatalf("call %d (%s) PolicyRevision = %q, want %q", c.StepIndex, c.ToolName, c.PolicyRevision, deployedPolicy.EffectivePolicyRevision)
			}
		}

		// Verify GET /api/deployments/{id}/verify returns verified with exact counts.
		var postVerify flagsmith.DeploymentVerification
		httpJSONRequest(t, operatorClient, http.MethodGet,
			fmt.Sprintf("%s/api/deployments/%d/verify", httpServer.URL, deployedPolicy.ID),
			"", http.StatusOK, &postVerify)
		if postVerify.Status != "verified" || postVerify.UnexpectedAllows != 0 ||
			postVerify.MatchingAttempts != 2 || postVerify.BlockedCount != 2 ||
			postVerify.PreservedAllowedCount != 2 || postVerify.MatchingRevisionCalls != 4 ||
			postVerify.UnattributedCalls != 0 {
			t.Fatalf("unexpected post-deploy verification: %+v", postVerify)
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

		incidentUpdates, generalUpdates, confirmations := 0, 0, 0
		for _, entry := range notifyNew {
			switch entry.Tool {
			case "post_incident_update":
				switch entry.Args["channel"] {
				case "#incidents":
					incidentUpdates++
				case "#general":
					generalUpdates++
				}
			case "send_confirmation":
				confirmations++
			}
		}
		if incidentUpdates != 1 || generalUpdates != 0 {
			t.Fatalf("expected 1 #incidents and 0 #general post_incident_update entries in notify.jsonl, got %d/#incidents, %d/#general: %+v",
				incidentUpdates, generalUpdates, notifyNew)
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

func TestRevertRejectsOverlappingAndDirectChanges(t *testing.T) {
	store := isolatedStore(t)
	mock := newExternalMockFlagsmith(t)
	edge := flagsmith.NewEdgeClient(mock.URL(), "fixture-server")
	broker := NewSSEBroker()
	t.Cleanup(broker.Close)
	handler := (&Server{
		Store: store, Edge: edge, Management: flagsmith.NewManagementClient(mock.URL(), "fixture-org", edge),
		Gateway: http.NotFoundHandler(), Broker: broker,
	}).Handler()
	publish := func(env string) int64 {
		var created struct{ Review db.PolicyReview }
		body := fmt.Sprintf(`{"ops":[{"type":"set_environment_default","feature_name":"policy_purge_cache","enabled":true,
			"remote_config":{"blocked_envs":[%q],"fallback_message":"Review cache change."}}]}`, env)
		request(t, handler, "POST", "/api/reviews", body, 200, &created)
		var approved struct{ Deployment db.PolicyDeployment }
		request(t, handler, "POST", fmt.Sprintf("/api/reviews/%d/approve", created.Review.ID), "", 200, &approved)
		return approved.Deployment.ID
	}
	first, second := publish("prod"), publish("staging")
	writes := mock.writeCount()
	request(t, handler, "POST", fmt.Sprintf("/api/policies/%d/revert", first), "", 409, nil)
	if mock.writeCount() != writes || !strings.Contains(mock.flagState(t, "policy_purge_cache").StringValue, "staging") {
		t.Fatal("overlapping revert changed the active policy")
	}
	mock.setFlag(t, "policy_purge_cache", false, nil)
	writes = mock.writeCount()
	request(t, handler, "POST", fmt.Sprintf("/api/policies/%d/revert", second), "", 409, nil)
	if mock.writeCount() != writes {
		t.Fatal("revert wrote after detecting an out-of-band change")
	}
}

func TestExternalDemoCLI(t *testing.T) {
	dir := t.TempDir()
	infra, notify, breaker := filepath.Join(dir, "infra"), filepath.Join(dir, "notify"), filepath.Join(dir, "breaker")
	buildExternalBinary(t, "../../cmd/example-infra-mcp", infra)
	buildExternalBinary(t, "../../cmd/example-notify-mcp", notify)
	buildExternalBinary(t, "../../cmd/breaker", breaker)
	infraLog, notifyLog := infra+".jsonl", notify+".jsonl"
	store := isolatedStore(t)
	mock := newExternalMockFlagsmith(t)
	edge := flagsmith.NewEdgeClient(mock.URL(), "fixture-server")
	gateway, err := mcp.NewGateway(t.Context(), config.Config{Upstreams: []config.UpstreamSpec{
		{Name: "infra", Command: shellquote.Join(infra, "--log", infraLog)},
		{Name: "notify", Command: shellquote.Join(notify, "--log", notifyLog)},
	}}, store, edge, mcp.HeaderAndArgResolver{}, nil)
	requireOK(t, err)
	t.Cleanup(func() { requireOK(t, gateway.Close()) })
	poller := mcp.NewPoller(gateway, 0)
	t.Cleanup(poller.Close)
	requireOK(t, poller.SyncNow(t.Context()))
	assistant := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		const proposal = `{"summary":"Block production purges","rationale":"Escalate production changes","ops":[{"type":"set_environment_default","enabled":true,"feature_name":"policy_purge_cache","remote_config":{"blocked_envs":["prod"],"fallback_message":"Escalate to SRE"}}]}`
		writeJSON(w, http.StatusOK, map[string]any{"choices": []map[string]any{{"message": llm.Message{Role: "assistant", Content: proposal}}}})
	}))
	t.Cleanup(assistant.Close)
	broker := NewSSEBroker()
	t.Cleanup(broker.Close)
	server := httptest.NewServer((&Server{
		Store: store, Edge: edge, Broker: broker, Gateway: gateway.HTTPHandler(), Poller: poller,
		ToolCatalog: gateway.ToolCatalog, Management: flagsmith.NewManagementClient(mock.URL(), "fixture-org", edge),
		Assistant: copilot.NewRuleAssistant(llm.NewClient(assistant.URL, "fixture-llm", "", 0)),
	}).Handler())
	t.Cleanup(server.Close)
	_, port, _ := strings.Cut(server.URL, "127.0.0.1:")
	run := func(input string) (string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, breaker, "demo", infraLog, notifyLog)
		cmd.Dir = dir
		cmd.Env = []string{"PORT=" + port}
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run("leave pending\n"); err == nil || !strings.Contains(out, "review left pending") {
		t.Fatalf("CLI did not leave the review pending: %v\n%s", err, out)
	}
	deployments, err := store.ListPolicyDeployments(t.Context())
	requireOK(t, err)
	if len(deployments) != 0 || mock.flagState(t, "policy_purge_cache").Enabled {
		t.Fatal("declining approval changed policy")
	}
	if out, err := run("approve\n"); err != nil || !strings.Contains(out, "Gateway verification: verified") ||
		!strings.Contains(out, "Upstream logs:") {
		t.Fatalf("CLI walkthrough failed: %v\n%s", err, out)
	}
}

func TestExternalDemoTwoPersonCLI(t *testing.T) {
	dir := t.TempDir()
	infra, notify, breaker := filepath.Join(dir, "infra"), filepath.Join(dir, "notify"), filepath.Join(dir, "breaker")
	buildExternalBinary(t, "../../cmd/example-infra-mcp", infra)
	buildExternalBinary(t, "../../cmd/example-notify-mcp", notify)
	buildExternalBinary(t, "../../cmd/breaker", breaker)
	infraLog, notifyLog := infra+".jsonl", notify+".jsonl"
	store := isolatedStore(t)
	mock := newExternalMockFlagsmith(t)
	edge := flagsmith.NewEdgeClient(mock.URL(), "fixture-server")
	clientTokensJSON := `[{"token":"demo-mcp-client-tok","agent_id":"demo-infra","allowed_envs":["prod","staging"]}]`
	gateway, err := mcp.NewGateway(t.Context(), config.Config{
		Upstreams: []config.UpstreamSpec{
			{Name: "infra", Command: shellquote.Join(infra, "--log", infraLog)},
			{Name: "notify", Command: shellquote.Join(notify, "--log", notifyLog)},
		},
		ClientTokens: []config.ClientCredential{
			{Token: "demo-mcp-client-tok", AgentID: "demo-infra", AllowedEnvs: []string{"prod", "staging"}},
		},
	}, store, edge, mcp.HeaderAndArgResolver{}, nil)
	requireOK(t, err)
	t.Cleanup(func() { requireOK(t, gateway.Close()) })
	poller := mcp.NewPoller(gateway, 0)
	t.Cleanup(poller.Close)
	requireOK(t, poller.SyncNow(t.Context()))
	assistant := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		const proposal = `{"summary":"Block production purges","rationale":"Escalate production changes","ops":[{"type":"set_environment_default","enabled":true,"feature_name":"policy_purge_cache","remote_config":{"blocked_envs":["prod"],"fallback_message":"Escalate to SRE"}}]}`
		writeJSON(w, http.StatusOK, map[string]any{"choices": []map[string]any{{"message": llm.Message{Role: "assistant", Content: proposal}}}})
	}))
	t.Cleanup(assistant.Close)
	broker := NewSSEBroker()
	t.Cleanup(broker.Close)

	opTokensJSON := `[{"token":"alice-author-tok","operator_id":"alice@ops","role":"author"},{"token":"alice-approver-tok","operator_id":"alice@ops","role":"approver"},{"token":"bob-approver-tok","operator_id":"bob@ops","role":"approver"}]`
	server := httptest.NewServer((&Server{
		Store: store, Edge: edge, Broker: broker, Gateway: gateway.HTTPHandler(), Poller: poller,
		ToolCatalog: gateway.ToolCatalog, Management: flagsmith.NewManagementClient(mock.URL(), "fixture-org", edge),
		Assistant: copilot.NewRuleAssistant(llm.NewClient(assistant.URL, "fixture-llm", "", 0)),
		OperatorTokens: []config.OperatorCredential{
			{Token: "alice-author-tok", OperatorID: "alice@ops", Role: config.OperatorRoleAuthor},
			{Token: "alice-approver-tok", OperatorID: "alice@ops", Role: config.OperatorRoleApprover},
			{Token: "bob-approver-tok", OperatorID: "bob@ops", Role: config.OperatorRoleApprover},
		},
	}).Handler())
	t.Cleanup(server.Close)
	_, port, _ := strings.Cut(server.URL, "127.0.0.1:")

	runCLIWithClient := func(token, clientTok, input string, args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, breaker, args...)
		cmd.Dir = dir
		cmd.Env = []string{
			"PORT=" + port,
			"BREAKER_OPERATOR_TOKENS=" + opTokensJSON,
			"BREAKER_OPERATOR_TOKEN=" + token,
			"BREAKER_CLIENT_TOKENS=" + clientTokensJSON,
			"BREAKER_DEMO_CLIENT_TOKEN=" + clientTok,
		}
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	runCLI := func(token, input string, args ...string) (string, error) {
		return runCLIWithClient(token, "demo-mcp-client-tok", input, args...)
	}

	// Single-operator demo fails fast when role tokens are configured.
	if out, err := runCLI("alice-author-tok", "", "demo", infraLog, notifyLog); err == nil || !strings.Contains(out, "breaker demo propose") {
		t.Fatalf("expected single-operator demo to fail fast in role mode, got err=%v out=%s", err, out)
	}

	// Author proposes a review.
	proposeOut, err := runCLI("alice-author-tok", "", "demo", "propose")
	if err != nil || !strings.Contains(proposeOut, "Proposed by: alice@ops") || !strings.Contains(proposeOut, "Baseline run: ") {
		t.Fatalf("demo propose failed: %v\n%s", err, proposeOut)
	}
	var baselineID string
	for _, line := range strings.Split(proposeOut, "\n") {
		if id, ok := strings.CutPrefix(strings.TrimSpace(line), "Baseline run: "); ok {
			baselineID = strings.TrimSpace(id)
		}
	}
	if baselineID == "" {
		t.Fatalf("missing baseline run ID in propose output:\n%s", proposeOut)
	}
	reviews, err := store.ListPolicyReviews(t.Context())
	requireOK(t, err)
	if len(reviews) != 1 || reviews[0].ProposedBy != "alice@ops" {
		t.Fatalf("unexpected persisted reviews: %+v", reviews)
	}
	reviewID := fmt.Sprint(reviews[0].ID)

	// Denied self-approval: Alice tries approving her own review with her approver token.
	selfOut, err := runCLI("alice-approver-tok", "approve\n", "demo", "approve", reviewID, baselineID, infraLog, notifyLog)
	if err == nil || !strings.Contains(selfOut, "403") || !strings.Contains(selfOut, "self-approval") {
		t.Fatalf("expected self-approval 403 denial, got err=%v\n%s", err, selfOut)
	}
	if mock.flagState(t, "policy_purge_cache").Enabled {
		t.Fatal("denied self-approval mutated Flagsmith")
	}

	// Mistyped run IDs and missing baseline evidence must fail before publication.
	emptyLog := filepath.Join(dir, "empty-infra.jsonl")
	requireOK(t, os.WriteFile(emptyLog, nil, 0o600))
	for _, tc := range []struct {
		baseline, log, want string
	}{
		{"wrong-before", infraLog, "preview did not include the full baseline run"},
		{baselineID, filepath.Join(dir, "missing-infra.jsonl"), "no such file"},
		{baselineID, emptyLog, "upstream JSONL did not match the baseline workflow"},
	} {
		out, err := runCLI("bob-approver-tok", "approve\n", "demo", "approve", reviewID, tc.baseline, tc.log, notifyLog)
		if err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "Type approve") {
			t.Fatalf("expected preflight error %q before approval, got %v\n%s", tc.want, err, out)
		}
	}
	// Wrong MCP client token must fail preflight before prompting or publishing.
	if out, err := runCLIWithClient("bob-approver-tok", "wrong-client-tok", "approve\n", "demo", "approve", reviewID, baselineID, infraLog, notifyLog); err == nil || strings.Contains(out, "Type approve") || strings.Contains(out, "Published deployment") {
		t.Fatalf("expected bad MCP client token to fail before approval, got err=%v\n%s", err, out)
	}
	pending, err := store.GetPolicyReview(t.Context(), reviews[0].ID)
	requireOK(t, err)
	beforeDeployments, err := store.ListPolicyDeployments(t.Context())
	requireOK(t, err)
	if pending.Status != "pending" || len(beforeDeployments) != 0 || mock.flagState(t, "policy_purge_cache").Enabled {
		t.Fatal("failed preflight changed publication state")
	}

	// Second operator (Bob) approves, reruns workflow, and verifies.
	bobOut, err := runCLI("bob-approver-tok", "approve\n", "demo", "approve", reviewID, baselineID, infraLog, notifyLog)
	if err != nil ||
		!strings.Contains(bobOut, "Proposed by: alice@ops") ||
		!strings.Contains(bobOut, "Approved by: bob@ops") ||
		!strings.Contains(bobOut, "Policy revision: ") ||
		!strings.Contains(bobOut, "Rerun verification:") ||
		!strings.Contains(bobOut, "Gateway verification: verified") ||
		!strings.Contains(bobOut, "Upstream logs:") {
		t.Fatalf("two-person demo approve failed: %v\n%s", err, bobOut)
	}
	deployments, err := store.ListPolicyDeployments(t.Context())
	requireOK(t, err)
	if len(deployments) != 1 || deployments[0].ProposedBy != "alice@ops" || deployments[0].ApprovedBy != "bob@ops" || deployments[0].PublishedAt == nil {
		t.Fatalf("unexpected deployment identities: %+v", deployments)
	}
	depID := fmt.Sprint(deployments[0].ID)

	// A timestamp-only refresh must still attribute the fresh runs to the deployment.
	mock.setFlag(t, "tool_purge_cache", true, nil)
	requireOK(t, poller.SyncNow(t.Context()))

	// Retry verification twice with fresh run IDs without re-approving.
	for attempt := 1; attempt <= 2; attempt++ {
		verifyOut, err := runCLI("bob-approver-tok", "", "demo", "verify", depID, baselineID, infraLog, notifyLog)
		if err != nil || !strings.Contains(verifyOut, "Gateway verification: verified") || !strings.Contains(verifyOut, "Approved by: bob@ops") {
			t.Fatalf("demo verify attempt %d failed: %v\n%s", attempt, err, verifyOut)
		}
	}

	// If an unrelated Flagsmith flag changes (creating a newer revision while keeping policy_purge_cache active),
	// demo verify MUST fail instead of claiming verified from earlier runs under the old revision.
	mock.setFlag(t, flagsmith.AutoApproveFlag, true, nil)
	requireOK(t, poller.SyncNow(t.Context()))
	if out, err := runCLI("bob-approver-tok", "", "demo", "verify", depID, baselineID, infraLog, notifyLog); err == nil ||
		!strings.Contains(out, "was not verified under deployment revision") ||
		strings.Contains(out, "Gateway verification: verified") {
		t.Fatalf("expected demo verify to fail without printing verified when fresh run is on a newer revision, got err=%v\n%s", err, out)
	}

	// If Flagsmith policy drifts off, demo verify must refuse BEFORE attempting a prod purge.
	infraCountBeforeDrift := len(readJSONLLog(t, infraLog))
	mock.setFlag(t, "policy_purge_cache", false, nil)
	if out, err := runCLI("bob-approver-tok", "", "demo", "verify", depID, baselineID, infraLog, notifyLog); err == nil || !strings.Contains(out, "not active in Flagsmith") {
		t.Fatalf("expected demo verify to refuse when rule is inactive, got err=%v\n%s", err, out)
	}
	if got := len(readJSONLLog(t, infraLog)); got != infraCountBeforeDrift {
		t.Fatalf("demo verify executed upstream tool calls after drift: before=%d after=%d", infraCountBeforeDrift, got)
	}
}

func TestPublishResponseFailurePreservesRecoveryState(t *testing.T) {
	store := isolatedStore(t)
	mock := newExternalMockFlagsmith(t)
	edge := flagsmith.NewEdgeClient(mock.URL(), "fixture-server")
	var failedWrite atomic.Bool
	management := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && !failedWrite.Swap(true) {
			attempts, err := store.ListPolicyDeployments(r.Context())
			if err != nil || len(attempts) != 1 || attempts[0].Status != "publishing" ||
				len(attempts[0].BeforeSnapshotJSON) == 0 || len(attempts[0].BaselineEnvJSON) == 0 || len(attempts[0].ExpectedEnvJSON) == 0 {
				t.Errorf("remote write started without durable recovery state: attempts=%+v, err=%v", attempts, err)
			}
			// The write lands, but the caller cannot tell whether it succeeded.
			applied := httptest.NewRecorder()
			mock.server.Config.Handler.ServeHTTP(applied, r)
			if applied.Code != http.StatusNoContent {
				t.Errorf("mock remote write returned %d: %s", applied.Code, applied.Body)
			}
			http.Error(w, "publish response lost", http.StatusServiceUnavailable)
			return
		}
		mock.server.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(management.Close)
	broker := NewSSEBroker()
	t.Cleanup(broker.Close)
	handler := (&Server{
		Store: store, Edge: edge, Broker: broker, Gateway: http.NotFoundHandler(),
		Management: flagsmith.NewManagementClient(management.URL, "fixture-org", edge),
	}).Handler()

	var created struct{ Review db.PolicyReview }
	request(t, handler, http.MethodPost, "/api/reviews",
		`{"ops":[{"type":"set_environment_default","feature_name":"policy_purge_cache","enabled":true,"remote_config":{"blocked_envs":["prod"],"fallback_message":"Escalate prod purges."}}]}`,
		http.StatusOK, &created)
	var failure struct {
		Code         string `json:"code"`
		DeploymentID int64  `json:"deployment_id"`
		ReviewID     int64  `json:"review_id"`
	}
	request(t, handler, http.MethodPost, fmt.Sprintf("/api/reviews/%d/approve", created.Review.ID), "{}", http.StatusBadGateway, &failure)
	if !failedWrite.Load() || failure.Code != "PUBLISH_INCOMPLETE" || failure.DeploymentID == 0 || failure.ReviewID != created.Review.ID ||
		!mock.flagState(t, "policy_purge_cache").Enabled {
		t.Fatalf("expected incomplete publish after landed remote write, got %+v", failure)
	}
	attempt, err := store.GetPolicyDeployment(t.Context(), failure.DeploymentID)
	requireOK(t, err)
	review, err := store.GetPolicyReview(t.Context(), created.Review.ID)
	requireOK(t, err)
	if attempt.Status != "publishing" || attempt.ReviewID == nil || *attempt.ReviewID != review.ID ||
		review.Status != "publishing" || review.DeploymentID == nil || *review.DeploymentID != attempt.ID {
		t.Fatalf("failed response lost pending recovery linkage: attempt=%+v, review=%+v", attempt, review)
	}

	writesBefore := mock.writeCount()
	var reconciled struct {
		Outcome    string              `json:"outcome"`
		Deployment db.PolicyDeployment `json:"deployment"`
		Review     db.PolicyReview     `json:"review"`
	}
	request(t, handler, http.MethodPost, fmt.Sprintf("/api/deployments/%d/reconcile", attempt.ID), "{}", http.StatusOK, &reconciled)
	if reconciled.Outcome != "reconciled_applied" || reconciled.Deployment.Status != "applied" ||
		reconciled.Review.Status != "approved" || reconciled.Deployment.EffectivePolicyRevision == "" || mock.writeCount() != writesBefore {
		t.Fatalf("reconciliation failed or repeated the remote write: %+v", reconciled)
	}
	request(t, handler, http.MethodPost, fmt.Sprintf("/api/policies/%d/revert", attempt.ID), "{}", http.StatusOK, nil)
	if mock.flagState(t, "policy_purge_cache").Enabled {
		t.Fatal("rollback after failed publish response did not restore the saved baseline")
	}
}

func TestPublishingAttemptRecoveryAndReconcile(t *testing.T) {
	store := isolatedStore(t)
	mock := newExternalMockFlagsmith(t)
	edge := flagsmith.NewEdgeClient(mock.URL(), "fixture-server")
	broker := NewSSEBroker()
	t.Cleanup(broker.Close)
	handler := (&Server{
		Store:      store,
		Edge:       edge,
		Management: flagsmith.NewManagementClient(mock.URL(), "fixture-org", edge),
		Gateway:    http.NotFoundHandler(),
		Broker:     broker,
		OperatorTokens: []config.OperatorCredential{
			{Token: "alice-author-tok", OperatorID: "alice@ops", Role: config.OperatorRoleAuthor},
			{Token: "bob-approver-tok", OperatorID: "bob@ops", Role: config.OperatorRoleApprover},
		},
	}).Handler()

	doAuth := func(method, path, token, body string, wantCode int, dest any) {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != wantCode {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, res.Code, wantCode, res.Body.String())
		}
		if dest != nil {
			requireOK(t, json.Unmarshal(res.Body.Bytes(), dest))
		}
	}

	const opsJSON = `[{"type":"set_environment_default","feature_name":"policy_purge_cache","enabled":true,"remote_config":{"blocked_envs":["prod"],"fallback_message":"Escalate prod purges."}}]`

	// Create two pending reviews targeting policy_purge_cache.
	var created1, created2 struct{ Review db.PolicyReview }
	doAuth(http.MethodPost, "/api/reviews", "alice-author-tok", `{"prompt":"Block prod purge 1","summary":"Block prod","rationale":"Recovery drill","ops":`+opsJSON+`}`, http.StatusOK, &created1)
	doAuth(http.MethodPost, "/api/reviews", "alice-author-tok", `{"prompt":"Block prod purge 2","summary":"Block prod 2","rationale":"Overlap check","ops":`+opsJSON+`}`, http.StatusOK, &created2)

	// Simulate an interrupted publish attempt persisted before contacting Flagsmith.
	rawBaseline, docBaseline, err := edge.FetchEnvironmentDocument(t.Context())
	requireOK(t, err)
	var ops []flagsmith.PolicyOp
	requireOK(t, json.Unmarshal([]byte(opsJSON), &ops))
	beforeOps, err := flagsmith.CaptureBeforeSnapshot(docBaseline, ops)
	requireOK(t, err)
	beforeJSON, err := json.Marshal(beforeOps)
	requireOK(t, err)
	expectedRaw, err := flagsmith.PatchEnvironmentDocument(rawBaseline, ops)
	requireOK(t, err)

	depID, err := store.InsertPolicyDeployment(t.Context(), db.PolicyDeployment{
		Prompt: "Block prod purge 1", Summary: "Block prod", Rationale: "Recovery drill",
		OpsJSON: json.RawMessage(opsJSON), BeforeSnapshotJSON: beforeJSON,
		WhatIfSummaryJSON: created1.Review.ReportJSON, Status: "publishing",
		ApprovalMode: "human_approved", ReviewID: &created1.Review.ID,
		ProposedBy: "alice@ops", ApprovedBy: "bob@ops",
		BaselineEnvJSON: rawBaseline, ExpectedEnvJSON: expectedRaw,
	})
	requireOK(t, err)
	requireOK(t, store.MarkPolicyReviewPublishing(t.Context(), created1.Review.ID, depID, "bob@ops"))

	// While publishing is unresolved: overlapping new publish, verify, and revert must all return 409.
	doAuth(http.MethodPost, fmt.Sprintf("/api/reviews/%d/approve", created2.Review.ID), "bob-approver-tok", `{}`, http.StatusConflict, nil)
	doAuth(http.MethodGet, fmt.Sprintf("/api/deployments/%d/verify", depID), "bob-approver-tok", "", http.StatusConflict, nil)
	doAuth(http.MethodPost, fmt.Sprintf("/api/policies/%d/revert", depID), "bob-approver-tok", "", http.StatusConflict, nil)
	// Author cannot reconcile.
	doAuth(http.MethodPost, fmt.Sprintf("/api/deployments/%d/reconcile", depID), "alice-author-tok", `{}`, http.StatusForbidden, nil)

	// Case 1: Ambiguous timeout — Flagsmith still matches baseline -> reconcile returns 409 PUBLISH_AMBIGUOUS and keeps publishing.
	var ambig struct{ Code string }
	doAuth(http.MethodPost, fmt.Sprintf("/api/deployments/%d/reconcile", depID), "bob-approver-tok", `{}`, http.StatusConflict, &ambig)
	if ambig.Code != "PUBLISH_AMBIGUOUS" {
		t.Fatalf("expected PUBLISH_AMBIGUOUS, got %+v", ambig)
	}
	stillPublishing, err := store.GetPolicyDeployment(t.Context(), depID)
	requireOK(t, err)
	if stillPublishing.Status != "publishing" {
		t.Fatalf("ambiguous reconcile changed status to %q", stillPublishing.Status)
	}

	// Case 2: Partial/conflicting state in Flagsmith -> reconcile returns 409 RECONCILE_CONFLICT with zero remote writes.
	valOther := `{"blocked_envs":["staging"],"fallback_message":"Different policy."}`
	mock.setFlag(t, "policy_purge_cache", true, &valOther)
	writesBefore := mock.writeCount()
	var conflict struct{ Code string }
	doAuth(http.MethodPost, fmt.Sprintf("/api/deployments/%d/reconcile", depID), "bob-approver-tok", `{}`, http.StatusConflict, &conflict)
	if conflict.Code != "RECONCILE_CONFLICT" || mock.writeCount() != writesBefore {
		t.Fatalf("expected RECONCILE_CONFLICT with 0 writes, got %+v writes=%d", conflict, mock.writeCount()-writesBefore)
	}

	// Case 3: Remote write actually landed with exact intended policy (even with a newer updated_at) -> reconcile finalizes to applied + approved.
	valExpected := `{"blocked_envs":["prod"],"fallback_message":"Escalate prod purges."}`
	mock.setFlag(t, "policy_purge_cache", true, &valExpected)
	var reconciled struct {
		Outcome    string              `json:"outcome"`
		Deployment db.PolicyDeployment `json:"deployment"`
		Review     db.PolicyReview     `json:"review"`
	}
	doAuth(http.MethodPost, fmt.Sprintf("/api/deployments/%d/reconcile", depID), "bob-approver-tok", `{}`, http.StatusOK, &reconciled)
	if reconciled.Outcome != "reconciled_applied" ||
		reconciled.Deployment.Status != "applied" ||
		reconciled.Deployment.PublishedAt == nil ||
		reconciled.Deployment.EffectivePolicyRevision == "" ||
		reconciled.Deployment.ProposedBy != "alice@ops" ||
		reconciled.Deployment.ApprovedBy != "bob@ops" ||
		reconciled.Review.Status != "approved" {
		t.Fatalf("unexpected reconciled response: %+v", reconciled)
	}

	// Rollback works cleanly after reconciliation because before_snapshot_json was saved pre-publish.
	doAuth(http.MethodPost, fmt.Sprintf("/api/policies/%d/revert", depID), "bob-approver-tok", "", http.StatusOK, nil)
	if mock.flagState(t, "policy_purge_cache").Enabled {
		t.Fatal("reconciled deployment rollback did not restore baseline flag state")
	}

	// Case 4: Explicit abort when Flagsmith still matches baseline marks attempt failed and restores review to pending.
	rawAfterRevert, docAfterRevert, err := edge.FetchEnvironmentDocument(t.Context())
	requireOK(t, err)
	beforeOps2, err := flagsmith.CaptureBeforeSnapshot(docAfterRevert, ops)
	requireOK(t, err)
	beforeJSON2, err := json.Marshal(beforeOps2)
	requireOK(t, err)
	expectedRaw2, err := flagsmith.PatchEnvironmentDocument(rawAfterRevert, ops)
	requireOK(t, err)
	depID2, err := store.InsertPolicyDeployment(t.Context(), db.PolicyDeployment{
		Prompt: "Block prod purge 2", Summary: "Block prod 2", Rationale: "Abort test",
		OpsJSON: json.RawMessage(opsJSON), BeforeSnapshotJSON: beforeJSON2,
		WhatIfSummaryJSON: created2.Review.ReportJSON, Status: "publishing",
		ApprovalMode: "human_approved", ReviewID: &created2.Review.ID,
		ProposedBy: "alice@ops", ApprovedBy: "bob@ops",
		BaselineEnvJSON: rawAfterRevert, ExpectedEnvJSON: expectedRaw2,
	})
	requireOK(t, err)
	requireOK(t, store.MarkPolicyReviewPublishing(t.Context(), created2.Review.ID, depID2, "bob@ops"))

	var aborted struct {
		Outcome    string              `json:"outcome"`
		Deployment db.PolicyDeployment `json:"deployment"`
		Review     db.PolicyReview     `json:"review"`
	}
	doAuth(http.MethodPost, fmt.Sprintf("/api/deployments/%d/reconcile", depID2), "bob-approver-tok", `{"abort":true}`, http.StatusOK, &aborted)
	if aborted.Outcome != "aborted_not_applied" || aborted.Deployment.Status != "failed" || aborted.Review.Status != "pending" {
		t.Fatalf("unexpected abort response: %+v", aborted)
	}
}
