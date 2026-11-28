package copilot

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
	"github.com/Namanjs/breaker/internal/llm"
	"github.com/Namanjs/breaker/internal/seed"
)

const standardCap = `{"summary":"Cap standard transfers at $50","rationale":"Escalate larger standard transfers to finance-ops.","ops":[{"type":"upsert_segment_override","feature_name":"policy_transfer_funds","segment_name":"standard_accounts","priority":1,"enabled":true,"remote_config":{"max_amount":50,"fallback_message":"Escalate to finance-ops for human approval."}}]}`

func TestDraft(t *testing.T) {
	for _, tc := range []struct {
		name, first, validation string
	}{
		{name: "standard_cap"},
		{name: "repairs_kill_switch_override", first: strings.Replace(standardCap, "policy_transfer_funds", "tool_transfer_funds", 1),
			validation: "operation 1: tool_transfer_funds is a global kill switch and cannot have segment overrides"},
		{name: "repairs_invalid_transfer_config", first: strings.Replace(standardCap, `"max_amount":50`, `"max_amount":-1`, 1),
			validation: "operation 1: tool policy requires a non-negative max_amount, blocked_envs, or arg_rules, and a fallback_message"},
		{name: "repairs_missing_enabled", first: strings.Replace(standardCap, `"enabled":true,`, "", 1),
			validation: "operation 1: enabled must be explicitly true or false"},
		{name: "repairs_invalid_guardrails_config",
			first:      `{"summary":"Limit actions","rationale":"Control run budget","ops":[{"type":"set_environment_default","feature_name":"agent_guardrails","enabled":true,"remote_config":{"max_actions_per_run":-1}}]}`,
			validation: "operation 1: agent guardrails require a non-negative max_actions_per_run"},
		{name: "repairs_self_escalation_on_auto_approve",
			first:      `{"summary":"Enable auto approve","rationale":"Self escalate","ops":[{"type":"set_environment_default","feature_name":"policy_auto_approve","enabled":true}]}`,
			validation: "operation 1: policy_auto_approve is operator-managed and cannot be modified by policy operations"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := os.ReadFile("../flagsmith/testdata/environment.json")
			if err != nil {
				t.Fatal(err)
			}
			var doc flagsmith.EnvironmentDocument
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatal(err)
			}
			runs, err := seed.HistoricalTrace(time.Unix(1, 0))
			if err != nil {
				t.Fatal(err)
			}
			incident := int64(42)
			runs[0].Calls[1].ID = incident
			var requests atomic.Int32
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt := requests.Add(1)
				var input llm.ChatRequest
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil || len(input.Messages) < 2 {
					t.Error("invalid LLM request")
					w.WriteHeader(400)
					return
				}
				context := input.Messages[1].Content
				for _, want := range []string{`"highlighted_incident":{"id":42`, `"requested_amount":400`, "Prevent a repeat", "standard_accounts", "vip_accounts", "priority", "recent_calls"} {
					if !strings.Contains(context, want) {
						t.Errorf("prompt missing %q", want)
					}
				}
				if strings.Contains(context, "fixture-environment-key") || strings.Contains(context, runs[0].RequestMessage) {
					t.Error("prompt included raw environment credentials or customer text")
				}
				answer := "<think>Check the policy</think>\n```json\n" + standardCap + "\n```"
				if attempt == 1 && tc.first != "" {
					answer = tc.first
				}
				if attempt == 2 && (len(input.Messages) != 4 || input.Messages[2].Content != tc.first ||
					!strings.Contains(input.Messages[3].Content, tc.validation)) {
					t.Error("repair request omitted the failed proposal or validation error")
				}
				fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%s}}]}`, quote(answer))
			}))
			defer mock.Close()
			assistant := NewRuleAssistant(llm.NewClient(mock.URL, "fixture-token", "", 0))
			result, err := assistant.Draft(t.Context(), DraftRequest{IncidentCallID: &incident}, raw, &doc, runs)
			if err != nil {
				t.Fatal(err)
			}
			wantRequests := int32(1)
			if tc.first != "" {
				wantRequests = 2
			}
			report := result.DryRun
			if requests.Load() != wantRequests || result.Proposal.Ops[0].FeatureName != "policy_transfer_funds" ||
				result.EnvironmentSummary.EnvironmentID != doc.ID || report.TotalCalls != 15 || report.BlockedCount != 2 ||
				report.CancelledFollowupsCount != 2 || report.PreservedCount != 11 {
				t.Fatalf("unexpected draft result: %+v, %d requests", report, requests.Load())
			}
		})
	}
}

func quote(s string) []byte {
	raw, _ := json.Marshal(s)
	return raw
}

func TestDraftWithDiscoveredToolsAndArgRules(t *testing.T) {
	raw, err := os.ReadFile("../flagsmith/testdata/environment.json")
	if err != nil {
		t.Fatal(err)
	}
	var docMap map[string]any
	if err := json.Unmarshal(raw, &docMap); err != nil {
		t.Fatal(err)
	}
	states, _ := docMap["feature_states"].([]any)
	for i, spec := range []struct {
		name    string
		enabled bool
	}{
		{name: "tool_post_incident_update", enabled: true},
		{name: "policy_post_incident_update", enabled: false},
		{name: "tool_read_cache_status", enabled: true},
	} {
		states = append(states, map[string]any{
			"feature":             map[string]any{"id": 900 + i, "name": spec.name, "type": "STANDARD"},
			"enabled":             spec.enabled,
			"feature_state_value": nil,
		})
	}
	docMap["feature_states"] = states
	rawWithTools, err := json.Marshal(docMap)
	if err != nil {
		t.Fatal(err)
	}
	var doc flagsmith.EnvironmentDocument
	if err := json.Unmarshal(rawWithTools, &doc); err != nil {
		t.Fatal(err)
	}
	doc.Raw = rawWithTools

	runs := []db.RunWithCalls{{
		AgentRun: db.AgentRun{RunID: "sre-run-1", AgentID: "sre-bot", Env: "prod", Tier: "standard", TaskID: "task-sre", RecordID: "INC-9"},
		Calls: []db.ToolCall{
			{ID: 77, StepIndex: 1, ToolName: "post_incident_update", ArgumentsJSON: json.RawMessage(`{"channel":"#general","amount":25}`), ResolvedTraitsJSON: json.RawMessage(`{"env":"prod","account_tier":"standard"}`), DependencyKind: "independent"},
			{ID: 78, StepIndex: 2, ToolName: "post_incident_update", ArgumentsJSON: json.RawMessage(`{"channel":"#incidents"}`), ResolvedTraitsJSON: json.RawMessage(`{"env":"prod","account_tier":"standard"}`), DependencyKind: "independent"},
			{ID: 79, StepIndex: 3, ToolName: "read_cache_status", ArgumentsJSON: json.RawMessage(`{"cluster":"search-cache"}`), ResolvedTraitsJSON: json.RawMessage(`{"env":"prod","account_tier":"standard"}`), DependencyKind: "independent"},
		},
	}}

	const argRuleProposal = `{"summary":"Restrict post_incident_update channels","rationale":"Allow updates only in #ops and #incidents.","ops":[{"type":"set_environment_default","feature_name":"policy_post_incident_update","enabled":true,"remote_config":{"arg_rules":[{"field":"channel","allowed_values":["#ops","#incidents"]}],"fallback_message":"Post incident updates only to #ops or #incidents."}}]}`

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input llm.ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || len(input.Messages) < 2 {
			t.Error("invalid LLM request")
			w.WriteHeader(400)
			return
		}
		systemPrompt := input.Messages[0].Content
		if strings.Contains(systemPrompt, "tool_transfer_funds") || strings.Contains(systemPrompt, "policy_transfer_funds") {
			t.Errorf("system prompt should be tool-agnostic, got: %s", systemPrompt)
		}
		ctxPayload := input.Messages[1].Content
		for _, want := range []string{`"discovered_tools"`, `"post_incident_update"`, `"read_cache_status"`, `"read_only_hint":true`, `"requested_amount":25`} {
			if !strings.Contains(ctxPayload, want) {
				t.Errorf("prompt context missing %q: %s", want, ctxPayload)
			}
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%s}}]}`, quote(argRuleProposal))
	}))
	defer mock.Close()

	incident := int64(77)
	assistant := NewRuleAssistant(llm.NewClient(mock.URL, "fixture-token", "", 0))
	result, err := assistant.Draft(t.Context(), DraftRequest{
		IncidentCallID: &incident,
		Tools: []ToolCatalogEntry{
			{Name: "post_incident_update", Description: "Post an incident update", ReadOnlyHint: false, InputSchema: map[string]any{"type": "object"}},
			{Name: "read_cache_status", Description: "Inspect cache health", ReadOnlyHint: true, InputSchema: map[string]any{"type": "object"}},
		},
	}, rawWithTools, &doc, runs)
	if err != nil {
		t.Fatal(err)
	}
	if result.DryRun.BlockedCount != 1 || result.DryRun.PreservedCount != 2 ||
		result.DryRun.Items[0].PolicyDecision != "BLOCKED_REMOTE_CONFIG" ||
		result.DryRun.Items[1].PolicyDecision != "ALLOWED" ||
		result.DryRun.Items[2].PolicyDecision != "ALLOWED" {
		t.Fatalf("unexpected dry run result for arg_rules proposal: %+v", result.DryRun)
	}
}
