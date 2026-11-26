package flagsmith

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFetchEnvironmentDocument(t *testing.T) {
	fixture := readFixture(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/environment-document/" ||
			r.Header.Get("X-Environment-Key") != "server-key" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write(fixture)
	}))
	defer server.Close()

	raw, doc, err := NewEdgeClient(server.URL+"/api/v1/", "server-key").FetchEnvironmentDocument(t.Context())
	requireOK(t, err)
	if !bytes.Equal(raw, fixture) || !bytes.Equal(doc.Raw, fixture) {
		t.Fatal("raw environment document was not preserved")
	}
	if doc.ID != 17 || doc.Project.ID != 23 || doc.APIKey != "fixture-environment-key" ||
		doc.UpdatedAt != "2026-11-25T10:00:00Z" || len(doc.Project.Segments) != 4 || len(doc.FeatureStates) != 9 {
		t.Fatalf("incorrect environment document: %+v", doc.Summary())
	}
	if summary := doc.Summary(); len(summary.Overrides) != 2 || summary.Flags[infraTool].Enabled {
		t.Fatalf("incorrect environment summary: %+v", summary)
	}
}

func TestRequestJSONReportsSafeErrorDetail(t *testing.T) {
	const envKey = "private-environment-key"
	const orgKey = "private-org-keyA"
	const path = "/environments/" + envKey + "/featurestates/1/"
	for _, body := range []func(string) string{
		func(endpoint string) string {
			return `  {"feature_state_value":["This field may not be null."],"echo":"` + endpoint + " " + orgKey + " " + envKey + `"}  `
		},
		func(string) string {
			message := "feature_state_value: This field may not be null. "
			return message + strings.Repeat("x", 512-len(message)-9) + orgKey
		},
		func(string) string {
			message := "feature_state_value: This field may not be null. "
			return message + strings.Repeat("x", 512-len(message)-len(orgKey)) + orgKey
		},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(body("http://" + r.Host + r.URL.RequestURI())))
		}))
		_, err := requestJSON(t.Context(), http.MethodPut, server.URL+path, "Authorization", "Api-Key "+orgKey, nil)
		server.Close()
		var status *responseError
		if !errors.As(err, &status) || status.Status != http.StatusBadRequest || !strings.Contains(err.Error(), "This field may not be null.") {
			t.Fatalf("expected HTTP validation detail, got %v", err)
		}
		for _, private := range []string{server.URL, envKey, orgKey, orgKey[:9]} {
			if strings.Contains(err.Error(), private) {
				t.Fatal("error detail contains request credentials or URL")
			}
		}
	}
}

func TestEvaluateIdentity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/identities/" ||
			r.Header.Get("X-Environment-Key") != "server-key" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		var body struct {
			Identifier string `json:"identifier"`
			Transient  bool   `json:"transient"`
			Traits     []struct {
				Key       string `json:"trait_key"`
				Value     any    `json:"trait_value"`
				Transient bool   `json:"transient"`
			} `json:"traits"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Identifier != "ticket-1" || !body.Transient || len(body.Traits) != 2 {
			t.Errorf("incorrect identity: %+v", body)
		}
		traits := make(map[string]any)
		for _, trait := range body.Traits {
			if !trait.Transient {
				t.Errorf("trait %q was not transient", trait.Key)
			}
			traits[trait.Key] = trait.Value
		}
		if traits["account_tier"] != "vip" || traits["amount"] != float64(400) {
			t.Errorf("incorrect traits: %v", traits)
		}
		_, _ = w.Write([]byte(`{"flags":[
			{"enabled":true,"feature":{"name":"policy_transfer_funds"},"feature_state_value":"{\"max_amount\":250,\"fallback_message\":\"Escalate\"}"},
			{"enabled":true,"feature":{"name":"agent_guardrails"},"feature_state_value":{"max_actions_per_run":6}}
		]}`))
	}))
	defer server.Close()

	result, err := NewEdgeClient(server.URL, "server-key").EvaluateIdentity(t.Context(), "ticket-1", map[string]any{
		"account_tier": "vip", "amount": 400,
	})
	requireOK(t, err)
	transfer, err := result.Flags[transferPolicy].ToolPolicy()
	requireOK(t, err)
	guardrails, err := result.Flags["agent_guardrails"].AgentGuardrails()
	requireOK(t, err)
	if transfer.MaxAmount == nil || *transfer.MaxAmount != 250 || transfer.FallbackMessage != "Escalate" || guardrails.MaxActionsPerRun != 6 {
		t.Fatalf("incorrect config: %+v, %+v", transfer, guardrails)
	}
	if _, err := (FlagEval{Value: "null"}).ToolPolicy(); err == nil {
		t.Fatal("missing config should return an error")
	}
}

func TestWaitForEdgeSync(t *testing.T) {
	fixture := readFixture(t)
	var mu sync.Mutex
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests++
		data := fixture
		if requests > 1 {
			data = bytes.Replace(fixture, []byte("T10:00:00Z"), []byte("T10:00:01Z"), 1)
		}
		_, _ = w.Write(data)
	}))
	defer server.Close()
	client := NewEdgeClient(server.URL, "server-key")

	raw, doc, err := client.WaitForEdgeSync(t.Context(), "2026-11-25T10:00:00Z", 2*time.Second)
	requireOK(t, err)
	if len(raw) == 0 || doc.UpdatedAt != "2026-11-25T10:00:01Z" {
		t.Fatal("Edge polling did not return the changed document")
	}
	_, latest, err := client.WaitForEdgeSync(t.Context(), doc.UpdatedAt, 50*time.Millisecond)
	if !errors.Is(err, ErrEdgeSyncTimeout) || latest == nil || latest.UpdatedAt != doc.UpdatedAt {
		t.Fatalf("expected latest document and timeout, got %+v, %v", latest, err)
	}
}

func TestNewOfflineClient(t *testing.T) {
	raw := bytes.Replace(readFixture(t), []byte("2026-11-25T10:00:00Z"), []byte("2026-11-25 10:00:00.000000"), 1)
	client, err := NewOfflineClient(raw)
	requireOK(t, err)
	defer client.Close(t.Context())

	t.Run("VIP and standard transfer policies", func(t *testing.T) {
		for tier, cap := range map[string]float64{"vip": 250, "standard": 500} {
			result, err := EvaluateOffline(t.Context(), client, "ticket-1", map[string]any{"account_tier": tier})
			requireOK(t, err)
			policy, err := result.Flags[transferPolicy].ToolPolicy()
			requireOK(t, err)
			if policy.MaxAmount == nil || *policy.MaxAmount != cap || !slices.Contains(result.MatchedSegments, tier+"_accounts") {
				t.Fatalf("unexpected %s result: %+v, %+v", tier, policy, result)
			}
		}
	})
	t.Run("20 percent rollout", func(t *testing.T) {
		matched := 0
		for i := range 1000 {
			id := fmt.Sprintf("breaker-rollout:ticket-%d", i)
			result, err := EvaluateOffline(t.Context(), client, id, nil)
			requireOK(t, err)
			inRollout := slices.Contains(result.MatchedSegments, rolloutSegment)
			if result.Flags[infraTool].Enabled != inRollout {
				t.Fatalf("cancel flag disagrees with rollout membership for %q", id)
			}
			again, err := EvaluateOffline(t.Context(), client, id, nil)
			requireOK(t, err)
			if again.Flags[infraTool].Enabled != inRollout {
				t.Fatalf("rollout membership changed for %q", id)
			}
			if inRollout {
				matched++
			}
		}
		if matched < 160 || matched > 240 {
			t.Fatalf("expected about 200 out of 1000 identities in rollout, got %d", matched)
		}
	})
	if _, err := NewOfflineClient([]byte(`{"api_key":"x","project":{},"feature_states":[null]}`)); err == nil {
		t.Fatal("null SDK state should return an error")
	}
}

func TestValidateOp(t *testing.T) {
	for _, tc := range []struct {
		name  string
		op    PolicyOp
		valid bool
	}{
		{"reject kill switch override", PolicyOp{Type: UpsertSegmentOverride, FeatureName: transferTool, SegmentName: vipSegment, Enabled: true}, false},
		{"allow kill switch cleanup", PolicyOp{Type: RemoveSegmentOverride, FeatureName: transferTool, SegmentName: vipSegment}, true},
		{"allow global switch", PolicyOp{Type: SetEnvironmentDefault, FeatureName: transferTool}, true},
		{"allow policy override", PolicyOp{Type: UpsertSegmentOverride, FeatureName: transferPolicy, SegmentName: standardSegment}, true},
		{"reject unsupported op", PolicyOp{Type: "delete_feature", FeatureName: transferTool}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateOp(tc.op); (err == nil) != tc.valid {
				t.Fatalf("unexpected validation result: %v", err)
			}
		})
	}
}

func TestEnsureBaselineSchema(t *testing.T) {
	fake, client := newManagementFixture(t, true)
	summary, err := client.EnsureBaselineSchema(t.Context())
	requireOK(t, err)
	fake.mu.Lock()
	writes := fake.writes
	rules := fake.rules
	fake.mu.Unlock()
	if len(summary.Flags) != 9 || len(summary.Segments) != 4 || len(summary.Overrides) != 2 || writes == 0 {
		t.Fatalf("incorrect baseline: %+v", summary)
	}
	for name, want := range map[string]testCondition{
		vipSegment:      {"EQUAL", "account_tier", "vip"},
		standardSegment: {"EQUAL", "account_tier", "standard"},
		rolloutSegment:  {"PERCENTAGE_SPLIT", "", "20"},
		"prod_env":      {"EQUAL", "env", "prod"},
	} {
		if rules[name] != want {
			t.Errorf("segment %q has condition %+v, want %+v", name, rules[name], want)
		}
	}
	second, err := client.EnsureBaselineSchema(t.Context())
	requireOK(t, err)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if second.UpdatedAt != summary.UpdatedAt || fake.writes != writes {
		t.Fatalf("second setup wrote to Management API: before %d, after %d", writes, fake.writes)
	}
}

func TestExperimentToggleKeepsAllocations(t *testing.T) {
	for _, tc := range []struct {
		name      string
		versioned bool
	}{{"versioned", true}, {"legacy", false}} {
		t.Run(tc.name, func(t *testing.T) {
			_, client := newManagementFixture(t, tc.versioned)
			baseline, err := client.EnsureBaselineSchema(t.Context())
			requireOK(t, err)
			if !baselineExperimentSplit(baseline.ExperimentVariants) {
				t.Fatalf("baseline split: %+v", baseline.ExperimentVariants)
			}
			off, err := client.ApplyOps(t.Context(), []PolicyOp{{Type: SetEnvironmentDefault, FeatureName: ExperimentTransferFlag}})
			requireOK(t, err)
			if !off.Synced || off.Summary.Flags[ExperimentTransferFlag].Enabled ||
				!reflect.DeepEqual(off.Summary.ExperimentVariants, baseline.ExperimentVariants) ||
				len(off.BeforeOps) != 1 || !off.BeforeOps[0].Enabled {
				t.Fatalf("toggle off or snapshot lost the experiment configuration: %+v", off)
			}
			on, err := client.RevertOps(t.Context(), off.BeforeOps)
			requireOK(t, err)
			if !on.Synced || !on.Summary.Flags[ExperimentTransferFlag].Enabled ||
				!reflect.DeepEqual(on.Summary.ExperimentVariants, baseline.ExperimentVariants) {
				t.Fatalf("toggle on lost the experiment configuration: %+v", on)
			}
			second, err := client.EnsureBaselineSchema(t.Context())
			requireOK(t, err)
			if second.UpdatedAt != on.Summary.UpdatedAt {
				t.Fatal("setup rewrote the already configured experiment")
			}
		})
	}
}

func TestUpsertAndRemoveSegmentOverride(t *testing.T) {
	t.Run("versioned", func(t *testing.T) { testUpsertAndRemoveSegmentOverride(t, true) })
	t.Run("legacy", func(t *testing.T) { testUpsertAndRemoveSegmentOverride(t, false) })
}

func testUpsertAndRemoveSegmentOverride(t *testing.T, versioned bool) {
	fake, client := newManagementFixture(t, versioned)
	_, err := client.EnsureBaselineSchema(t.Context())
	requireOK(t, err)
	ctx := t.Context()
	featureID := fake.featureID(transferPolicy)
	segmentID := fake.segmentID(standardSegment)
	value := `{"max_amount":200,"fallback_message":"Escalate"}`
	requireOK(t, client.UpsertSegmentOverride(ctx, 23, 17, "fixture-environment-key", featureID, segmentID, 1, true, &value))
	value = `{"max_amount":210,"fallback_message":"Escalate"}`
	requireOK(t, client.UpsertSegmentOverride(ctx, 23, 17, "fixture-environment-key", featureID, segmentID, 2, false, &value))
	assertOverride := func() {
		t.Helper()
		_, doc, err := client.edge.FetchEnvironmentDocument(ctx)
		requireOK(t, err)
		for _, item := range doc.Summary().Overrides {
			if item.SegmentName == standardSegment && item.FeatureName == transferPolicy {
				if item.Priority != 2 || item.Enabled || item.Value != value {
					t.Fatalf("unexpected override: %+v", item)
				}
				return
			}
		}
		t.Fatal("standard override is missing")
	}
	assertOverride()

	killSwitchID := fake.featureID(transferTool)
	if err := client.UpsertSegmentOverride(ctx, 23, 17, "fixture-environment-key", killSwitchID, segmentID, 0, true, nil); err == nil {
		t.Fatal("public Management API client let a segment mask the kill switch")
	}
	requireOK(t, client.RemoveSegmentOverride(ctx, 17, featureID, segmentID))
	requireOK(t, client.RemoveSegmentOverride(ctx, 17, featureID, segmentID))

	// Simulate overrides created out of band before another setup.
	requireOK(t, client.upsertSegmentOverride(ctx, 17, killSwitchID, segmentID, 0, false, nil))
	requireOK(t, client.upsertSegmentOverride(ctx, 17, featureID, segmentID, 1, true, &value))
	summary, err := client.EnsureBaselineSchema(ctx)
	requireOK(t, err)
	if len(summary.Overrides) != 2 {
		t.Fatalf("baseline did not remove unwanted overrides: %+v", summary.Overrides)
	}
}

func TestVerifyLive(t *testing.T) {
	_, client := newManagementFixture(t, true)
	_, err := client.EnsureBaselineSchema(t.Context())
	requireOK(t, err)
	report, err := client.VerifyLive(t.Context())
	requireOK(t, err)
	policy, err := report.OfflineEvaluation.Flags[transferPolicy].ToolPolicy()
	requireOK(t, err)
	if report.ProjectID != 23 || report.EnvironmentID != 17 || report.EnvironmentAPIKey != "fixture-environment-key" ||
		report.FlagCount != 9 || report.SegmentCount != 4 || report.ManagementFeatureCount != 9 ||
		report.ManagementSegmentCount != 4 || policy.MaxAmount == nil || *policy.MaxAmount != 250 ||
		!slices.Contains(report.OfflineEvaluation.MatchedSegments, vipSegment) || !report.EdgeEvaluation.Flags[transferTool].Enabled {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func readFixture(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/environment.json")
	requireOK(t, err)
	return raw
}

type testCondition struct{ Operator, Property, Value string }

type managementFixture struct {
	t         *testing.T
	mu        sync.Mutex
	writes    int
	versioned bool
	features  []Feature
	options   map[int][]managementOption
	segments  []Segment
	rules     map[string]testCondition
	states    []managementState
	links     map[int][]featureSegment
}

func newManagementFixture(t *testing.T, versioned bool) (*managementFixture, *ManagementClient) {
	t.Helper()
	fake := &managementFixture{
		t: t, versioned: versioned, rules: map[string]testCondition{}, links: map[int][]featureSegment{}, options: map[int][]managementOption{},
	}
	server := httptest.NewServer(http.HandlerFunc(fake.serveHTTP))
	t.Cleanup(server.Close)
	return fake, NewManagementClient(server.URL, "org-key", NewEdgeClient(server.URL, "server-key"))
}

func (f *managementFixture) featureID(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, feature := range f.features {
		if feature.Name == name {
			return feature.ID
		}
	}
	return 0
}

func (f *managementFixture) segmentID(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, segment := range f.segments {
		if segment.Name == name {
			return segment.ID
		}
	}
	return 0
}

func (f *managementFixture) serveHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.Path
	if path == "/environment-document/" || path == "/identities/" {
		if r.Header.Get("X-Environment-Key") != "server-key" {
			http.Error(w, "missing server key", http.StatusUnauthorized)
			return
		}
		if path == "/environment-document/" {
			f.write(w, f.environmentDocument())
		} else {
			var body struct {
				Identifier string `json:"identifier"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				f.t.Error(err)
			}
			doc := f.environmentDocument()
			raw, err := json.Marshal(doc)
			if err != nil {
				f.t.Error(err)
				w.WriteHeader(500)
				return
			}
			sdk, err := NewOfflineClient(raw)
			if err != nil {
				f.t.Error(err)
				w.WriteHeader(500)
				return
			}
			defer sdk.Close(r.Context())
			eval, err := EvaluateOffline(r.Context(), sdk, body.Identifier, nil)
			if err != nil {
				f.t.Error(err)
				w.WriteHeader(500)
				return
			}
			states := []FeatureState{}
			for name, flag := range eval.Flags {
				states = append(states, FeatureState{Feature: Feature{Name: name}, Enabled: flag.Enabled, Value: flag.Value})
			}
			f.write(w, map[string]any{"flags": states})
		}
		return
	}
	if r.Header.Get("Authorization") != "Api-Key org-key" {
		http.Error(w, "missing org key", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet {
		f.writes++
	}
	switch {
	case path == "/projects/23/features/":
		f.serveFeatures(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/projects/23/features/"):
		id := routeID(path)
		if id < 1 || id > len(f.features) {
			http.NotFound(w, r)
			return
		}
		f.writeFeature(w, f.features[id-1])
	case path == "/projects/23/segments/":
		f.serveSegments(w, r)
	case strings.HasPrefix(path, "/environments/fixture-environment-key/featurestates/"),
		strings.HasPrefix(path, "/features/featurestates/"):
		f.serveStates(w, r)
	case strings.HasPrefix(path, "/environments/17/features/") && strings.HasSuffix(path, "/versions/"):
		f.serveVersions(w, r)
	case strings.HasPrefix(path, featureSegmentsPath):
		f.serveLinks(w, r)
	default:
		f.t.Errorf("unexpected management request: %s %s", r.Method, r.URL)
		http.NotFound(w, r)
	}
}

func (f *managementFixture) environmentDocument() EnvironmentDocument {
	doc := EnvironmentDocument{ID: 17, APIKey: "fixture-environment-key", Project: Project{ID: 23, Name: "Breaker"}}
	doc.UpdatedAt = time.Date(2026, 11, 25, 0, 0, 0, f.writes, time.UTC).Format(time.RFC3339Nano)
	doc.Project.Segments = slices.Clone(f.segments)
	for _, state := range f.states {
		edgeState := FeatureState{Feature: f.features[state.Feature-1], Enabled: state.Enabled}
		if len(state.Value) != 0 {
			if err := json.Unmarshal(state.Value, &edgeState.Value); err != nil {
				f.t.Error(err)
			}
		}
		for _, allocation := range state.Allocations {
			for _, option := range f.options[state.Feature] {
				if option.ID == allocation.OptionID {
					edgeState.MultivariateValues = append(edgeState.MultivariateValues, multivariateValue{
						ID: allocation.ID, Option: &multivariateOption{ID: option.ID, Value: option.Value}, Percentage: allocation.Percentage,
					})
				}
			}
		}
		if state.FeatureSegment == 0 {
			doc.FeatureStates = append(doc.FeatureStates, edgeState)
			continue
		}
		for _, link := range f.links[state.Feature] {
			if link.ID == state.FeatureSegment {
				edgeState.FeatureSegment = &SegmentPriority{Priority: link.Priority}
				segment := &doc.Project.Segments[link.Segment-1]
				segment.FeatureStates = append(segment.FeatureStates, edgeState)
			}
		}
	}
	return doc
}

func (f *managementFixture) serveFeatures(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		f.write(w, map[string]any{"results": append([]Feature{}, f.features...), "next": nil})
		return
	}
	var body struct {
		Name           string             `json:"name"`
		Type           string             `json:"type"`
		DefaultEnabled *bool              `json:"default_enabled"`
		InitialValue   *string            `json:"initial_value"`
		Options        []managementOption `json:"multivariate_options"`
	}
	f.read(r, &body)
	expectedType := "STANDARD"
	if body.Name == ExperimentTransferFlag {
		expectedType = "MULTIVARIATE"
		if body.InitialValue == nil || *body.InitialValue != experimentControl || len(body.Options) != 2 {
			f.t.Error("experiment create must supply the baseline policy and both options")
		}
		for _, option := range body.Options {
			if option.Type != "unicode" || option.DefaultPercentage != 33 {
				f.t.Errorf("invalid experiment option: %+v", option)
			}
		}
	}
	if r.Method != http.MethodPost || body.Name == "" || body.Type != expectedType || body.DefaultEnabled == nil || *body.DefaultEnabled {
		f.t.Errorf("invalid feature create: %+v", body)
	}
	id := len(f.features) + 1
	feature := Feature{ID: id, Name: body.Name, Type: body.Type}
	f.features = append(f.features, feature)
	// Start every state with different values so setup must update the target environment.
	state := managementState{ID: 100 + id, Feature: id, Environment: 17, Value: json.RawMessage(`"old value"`)}
	for i, option := range body.Options {
		option.ID = 201 + i
		f.options[id] = append(f.options[id], option)
		state.Allocations = append(state.Allocations, managementAllocation{ID: 1 + i, OptionID: option.ID, Percentage: 25})
	}
	if f.versioned {
		state.Version = "00000000-0000-4000-8000-000000000001"
	}
	f.states = append(f.states, state)
	f.writeFeature(w, feature)
}

func (f *managementFixture) writeFeature(w http.ResponseWriter, feature Feature) {
	f.write(w, struct {
		Feature
		Options []managementOption `json:"multivariate_options"`
	}{feature, f.options[feature.ID]})
}

func (f *managementFixture) serveSegments(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		f.write(w, append([]Segment{}, f.segments...))
		return
	}
	var body struct {
		Name  string `json:"name"`
		Rules []struct {
			Type  string `json:"type"`
			Rules []struct {
				Type       string          `json:"type"`
				Conditions []testCondition `json:"conditions"`
			} `json:"rules"`
		} `json:"rules"`
	}
	f.read(r, &body)
	if r.Method != http.MethodPost || body.Name == "" || len(body.Rules) != 1 || body.Rules[0].Type != "ALL" || len(body.Rules[0].Rules) != 1 ||
		body.Rules[0].Rules[0].Type != "ANY" || len(body.Rules[0].Rules[0].Conditions) != 1 {
		f.t.Errorf("invalid segment rules: %+v", body)
		http.Error(w, "invalid rules", http.StatusBadRequest)
		return
	}
	condition := body.Rules[0].Rules[0].Conditions[0]
	f.rules[body.Name] = condition
	raw, err := json.Marshal([]any{map[string]any{"type": "ALL", "rules": []any{map[string]any{
		"type": "ANY", "conditions": []any{map[string]any{
			"operator": condition.Operator, "property_": condition.Property, "value": condition.Value,
		}},
	}}}})
	if err != nil {
		f.t.Error(err)
	}
	segment := Segment{ID: len(f.segments) + 1, Name: body.Name, Rules: raw}
	f.segments = append(f.segments, segment)
	f.write(w, segment)
}

func (f *managementFixture) serveStates(w http.ResponseWriter, r *http.Request) {
	nested := strings.HasPrefix(r.URL.Path, "/environments/")
	query := r.URL.Query()
	featureID, _ := strconv.Atoi(query.Get("feature"))
	if r.Method == http.MethodGet {
		if featureID <= 0 || (!nested && query.Get("environment") != "17") {
			f.t.Errorf("incorrect feature state filters: %s", query.Encode())
		}
		var results = []managementState{}
		for _, state := range f.states {
			if state.Feature == featureID && (!nested || state.FeatureSegment == 0) {
				results = append(results, state)
			}
		}
		f.write(w, results)
		return
	}
	if f.versioned {
		f.t.Error("versioned environment received a direct feature state write")
		http.Error(w, "use the environment feature version endpoint", http.StatusBadRequest)
		return
	}
	var body managementState
	f.read(r, &body)
	if !nested && len(body.Value) > 0 {
		var value struct {
			Type        string          `json:"type"`
			StringValue json.RawMessage `json:"string_value"`
		}
		if err := json.Unmarshal(body.Value, &value); err != nil || value.Type != "unicode" {
			f.t.Errorf("wrong segment state value: %s", body.Value)
		}
		body.Value = value.StringValue
	}
	if !nested && r.Method == http.MethodPost {
		body.ID = 200 + f.writes
		f.states = append(f.states, body)
		f.write(w, body)
		return
	}
	id := routeID(r.URL.Path)
	for i, current := range f.states {
		if current.ID == id && (nested && r.Method == http.MethodPut || !nested && r.Method == http.MethodPatch) {
			current.Enabled, current.Value = body.Enabled, body.Value
			if body.Allocations != nil {
				current.Allocations = body.Allocations
			}
			f.states[i] = current
			f.write(w, current)
			return
		}
	}
	http.NotFound(w, r)
}

func (f *managementFixture) serveVersions(w http.ResponseWriter, r *http.Request) {
	featureID := routeID(strings.TrimSuffix(r.URL.Path, "/versions/"))
	if !f.versioned || r.Method != http.MethodPost || featureID < 1 || featureID > len(f.features) {
		f.t.Errorf("unexpected version request: %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
		return
	}
	type change struct {
		Allocations []managementAllocation `json:"multivariate_feature_state_values"`
		Enabled     *bool                  `json:"enabled"`
		Value       struct {
			Type  string          `json:"type"`
			Value json.RawMessage `json:"string_value"`
		} `json:"feature_state_value"`
		Segment *struct {
			ID       int  `json:"segment"`
			Priority *int `json:"priority"`
		} `json:"feature_segment"`
	}
	var body struct {
		Publish bool     `json:"publish_immediately"`
		Create  []change `json:"feature_states_to_create"`
		Update  []change `json:"feature_states_to_update"`
		Delete  []int    `json:"segment_ids_to_delete_overrides"`
	}
	f.read(r, &body)
	if !body.Publish || len(body.Create)+len(body.Update)+len(body.Delete) == 0 {
		f.t.Error("version request must publish a change immediately")
		http.Error(w, "empty or unpublished version", http.StatusBadRequest)
		return
	}
	apply := func(entry change, create bool) {
		if entry.Enabled == nil || entry.Value.Type != "unicode" || len(entry.Value.Value) == 0 ||
			(entry.Segment == nil && create) || (entry.Segment != nil && (entry.Segment.ID < 1 || entry.Segment.ID > len(f.segments) || entry.Segment.Priority == nil)) {
			f.t.Errorf("invalid version state: %+v", entry)
			return
		}
		linkID := 0
		if entry.Segment != nil {
			links := f.links[featureID]
			i := slices.IndexFunc(links, func(link featureSegment) bool { return link.Segment == entry.Segment.ID })
			if create != (i < 0) {
				f.t.Error("version create/update array does not match whether the override exists")
				return
			}
			if create {
				linkID = 300 + f.writes
				f.links[featureID] = append(links, featureSegment{ID: linkID, Segment: entry.Segment.ID, Priority: *entry.Segment.Priority})
			} else {
				linkID = links[i].ID
				links[i].Priority = *entry.Segment.Priority
			}
		}
		if create {
			f.states = append(f.states, managementState{ID: 200 + f.writes, Feature: featureID, Environment: 17, FeatureSegment: linkID, Enabled: *entry.Enabled, Value: entry.Value.Value})
			return
		}
		for i, state := range f.states {
			if state.Feature == featureID && state.FeatureSegment == linkID {
				f.states[i].Enabled, f.states[i].Value = *entry.Enabled, entry.Value.Value
				if entry.Allocations != nil {
					f.states[i].Allocations = entry.Allocations
				}
				return
			}
		}
		f.t.Error("version update targets an unknown state")
	}
	for _, entry := range body.Create {
		apply(entry, true)
	}
	for _, entry := range body.Update {
		apply(entry, false)
	}
	for _, segmentID := range body.Delete {
		links := f.links[featureID]
		i := slices.IndexFunc(links, func(link featureSegment) bool { return link.Segment == segmentID })
		if i < 0 {
			f.t.Error("version removal must specify the project segment ID")
			continue
		}
		linkID := links[i].ID
		f.links[featureID] = slices.Delete(links, i, i+1)
		f.states = slices.DeleteFunc(f.states, func(state managementState) bool { return state.FeatureSegment == linkID })
	}
	w.WriteHeader(http.StatusCreated)
	f.write(w, map[string]bool{"published": true})
}

func (f *managementFixture) serveLinks(w http.ResponseWriter, r *http.Request) {
	if f.versioned && r.Method != http.MethodGet {
		f.t.Error("versioned environment received a direct feature-segment write")
		http.Error(w, "use the environment feature version endpoint", http.StatusBadRequest)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == featureSegmentsPath:
		id, _ := strconv.Atoi(r.URL.Query().Get("feature"))
		if r.URL.Query().Get("environment") != "17" {
			f.t.Error("missing expected environment filter")
		}
		f.write(w, append([]featureSegment{}, f.links[id]...))
	case r.Method == http.MethodPost && r.URL.Path == featureSegmentsPath:
		var body struct {
			Feature, Segment, Environment int
		}
		f.read(r, &body)
		if body.Environment != 17 || body.Feature <= 0 || body.Segment <= 0 {
			f.t.Errorf("invalid feature-segment create: %+v", body)
		}
		link := featureSegment{ID: 300 + f.writes, Segment: body.Segment, Priority: len(f.links[body.Feature])}
		f.links[body.Feature] = append(f.links[body.Feature], link)
		f.write(w, link)
	case r.Method == http.MethodPost && r.URL.Path == featureSegmentsPath+"update-priorities/":
		var updates []featureSegment
		f.read(r, &updates)
		for _, update := range updates {
			for _, links := range f.links {
				for i := range links {
					if links[i].ID == update.ID {
						links[i].Priority = update.Priority
					}
				}
			}
		}
		f.write(w, updates)
	case r.Method == http.MethodDelete:
		id := routeID(r.URL.Path)
		for featureID, links := range f.links {
			f.links[featureID] = slices.DeleteFunc(links, func(link featureSegment) bool { return link.ID == id })
		}
		f.states = slices.DeleteFunc(f.states, func(state managementState) bool { return state.FeatureSegment == id })
		w.WriteHeader(http.StatusNoContent)
	default:
		f.t.Errorf("unexpected override request: %s %s", r.Method, r.URL)
		http.NotFound(w, r)
	}
}

func routeID(path string) int {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	id, _ := strconv.Atoi(parts[len(parts)-1])
	return id
}

func (f *managementFixture) read(r *http.Request, body any) {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(body); err != nil {
		f.t.Errorf("decode %s body: %v", r.URL.Path, err)
	}
}

func (f *managementFixture) write(w http.ResponseWriter, body any) {
	if err := json.NewEncoder(w).Encode(body); err != nil {
		f.t.Error(err)
	}
}
