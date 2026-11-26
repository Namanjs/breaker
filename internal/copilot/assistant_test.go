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
			validation: "operation 1: tool policy requires a non-negative max_amount or blocked_envs, and a fallback_message"},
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
