package flagsmith

import (
	"encoding/json"
	"testing"

	"github.com/Namanjs/breaker/internal/db"
)

func TestValidateOpRejectsAutoApproveFlag(t *testing.T) {
	for _, op := range []PolicyOp{
		{Type: SetEnvironmentDefault, FeatureName: AutoApproveFlag, Enabled: true},
		{Type: UpsertSegmentOverride, FeatureName: AutoApproveFlag, SegmentName: standardSegment, Priority: 0, Enabled: true},
		{Type: RemoveSegmentOverride, FeatureName: AutoApproveFlag, SegmentName: standardSegment},
	} {
		if err := ValidateOp(op); err == nil {
			t.Fatalf("expected ValidateOp(%+v) to reject %s", op, AutoApproveFlag)
		}
	}
}

func TestEvaluateReviewChecks(t *testing.T) {
	raw := readFixture(t)
	var docMap map[string]any
	requireOK(t, json.Unmarshal(raw, &docMap))
	states, _ := docMap["feature_states"].([]any)
	// Add generic tools (post_incident_update, read_cache_status, purge_cache) to the fixture document.
	for _, name := range []string{"tool_post_incident_update", "tool_read_cache_status", "tool_purge_cache"} {
		states = append(states, map[string]any{
			"feature":             map[string]any{"id": 900 + len(states), "name": name, "type": "STANDARD"},
			"enabled":             true,
			"feature_state_value": nil,
		})
	}
	docMap["feature_states"] = states
	rawOn, err := json.Marshal(docMap)
	requireOK(t, err)

	stdTraits := json.RawMessage(`{"agent_id":"sre-bot","env":"prod","account_tier":"standard"}`)
	runs := []db.RunWithCalls{{
		AgentRun: db.AgentRun{RunID: "generic-run", AgentID: "sre-bot", Env: "prod", Tier: "standard", TaskID: "task-sre", RecordID: "SVC-1"},
		Calls: []db.ToolCall{
			{ID: 101, StepIndex: 1, ToolName: "read_cache_status", ArgumentsJSON: json.RawMessage(`{"cluster":"search-cache"}`), ResolvedTraitsJSON: stdTraits, DependencyKind: "independent"},
			{ID: 102, StepIndex: 2, ToolName: "purge_cache", ArgumentsJSON: json.RawMessage(`{"cluster":"search-cache"}`), ResolvedTraitsJSON: stdTraits, DependencyKind: "independent"},
			{ID: 103, StepIndex: 3, ToolName: "post_incident_update", ArgumentsJSON: json.RawMessage(`{"channel":"#ops"}`), ResolvedTraitsJSON: stdTraits, DependencyKind: "independent"},
		},
	}}

	t.Run("operator protected tool blocks hold proposal", func(t *testing.T) {
		ops := []PolicyOp{{Type: SetEnvironmentDefault, FeatureName: "tool_post_incident_update", Enabled: false}}
		report, err := Simulate(t.Context(), rawOn, runs, ops)
		requireOK(t, err)
		got := EvaluateReviewChecks(report, ops, nil, GuardOptions{
			ProtectedTools: []string{"post_incident_update"},
		})
		check := findGuardCheck(t, got, "no_safe_tool_blocks")
		if check.Passed || check.Detail != "Would block 1 protected tool call (post_incident_update)" {
			t.Fatalf("unexpected no_safe_tool_blocks check: %+v", check)
		}
	})

	t.Run("trusted ReadOnlyHint tool blocks hold proposal", func(t *testing.T) {
		ops := []PolicyOp{{Type: SetEnvironmentDefault, FeatureName: "tool_read_cache_status", Enabled: false}}
		report, err := Simulate(t.Context(), rawOn, runs, ops)
		requireOK(t, err)
		got := EvaluateReviewChecks(report, ops, nil, GuardOptions{
			ReadOnlyTools: []string{"read_cache_status"},
		})
		check := findGuardCheck(t, got, "no_safe_tool_blocks")
		if check.Passed || check.Detail != "Would block 1 protected tool call (read_cache_status)" {
			t.Fatalf("unexpected no_safe_tool_blocks check: %+v", check)
		}
	})

	t.Run("non-protected tool block passes no_safe_tool_blocks", func(t *testing.T) {
		ops := []PolicyOp{{Type: SetEnvironmentDefault, FeatureName: "tool_purge_cache", Enabled: false}}
		report, err := Simulate(t.Context(), rawOn, runs, ops)
		requireOK(t, err)
		got := EvaluateReviewChecks(report, ops, nil, GuardOptions{
			ProtectedTools: []string{"post_incident_update"},
			ReadOnlyTools:  []string{"read_cache_status"},
		})
		if check := findGuardCheck(t, got, "no_safe_tool_blocks"); !check.Passed {
			t.Fatalf("expected no_safe_tool_blocks to pass: %+v", check)
		}
	})

	t.Run("direct op disabling protected tool holds proposal even with zero calls in sample", func(t *testing.T) {
		onlyPurgeRuns := []db.RunWithCalls{{
			AgentRun: db.AgentRun{RunID: "purge-only", AgentID: "sre-bot", Env: "prod", Tier: "standard", TaskID: "task-purge", RecordID: "SVC-1"},
			Calls: []db.ToolCall{
				{ID: 201, StepIndex: 1, ToolName: "purge_cache", ArgumentsJSON: json.RawMessage(`{"cluster":"search-cache"}`), ResolvedTraitsJSON: stdTraits, DependencyKind: "independent"},
			},
		}}
		ops := []PolicyOp{
			{Type: SetEnvironmentDefault, FeatureName: "tool_purge_cache", Enabled: false},
			{Type: SetEnvironmentDefault, FeatureName: "tool_read_cache_status", Enabled: false},
		}
		report, err := Simulate(t.Context(), rawOn, onlyPurgeRuns, ops)
		requireOK(t, err)
		got := EvaluateReviewChecks(report, ops, nil, GuardOptions{
			ReadOnlyTools: []string{"read_cache_status"},
		})
		check := findGuardCheck(t, got, "no_safe_tool_blocks")
		if check.Passed {
			t.Fatalf("expected no_safe_tool_blocks to fail on direct protected tool op: %+v", check)
		}
	})

	t.Run("empty GuardOptions does not hardcode bundled read_data/send_message", func(t *testing.T) {
		ops := []PolicyOp{{Type: SetEnvironmentDefault, FeatureName: "tool_send_message", Enabled: false}}
		msgRuns := []db.RunWithCalls{{
			AgentRun: db.AgentRun{RunID: "msg-only", AgentID: "sre-bot", Env: "prod", Tier: "standard"},
			Calls: []db.ToolCall{
				{ID: 301, StepIndex: 1, ToolName: "send_message", ArgumentsJSON: json.RawMessage(`{"message":"hi"}`), ResolvedTraitsJSON: stdTraits, DependencyKind: "independent"},
			},
		}}
		report, err := Simulate(t.Context(), rawOn, msgRuns, ops)
		requireOK(t, err)
		got := EvaluateReviewChecks(report, ops, nil, GuardOptions{})
		if check := findGuardCheck(t, got, "no_safe_tool_blocks"); !check.Passed {
			t.Fatalf("empty options unexpectedly protected a bundled tool: %+v", check)
		}
	})
}

func findGuardCheck(t *testing.T, checks []GuardCheck, name string) GuardCheck {
	t.Helper()
	for _, check := range checks {
		if check.Name == name {
			return check
		}
	}
	t.Fatalf("guard check %q not found in %+v", name, checks)
	return GuardCheck{}
}

func TestReviewChecksRejectRegressionsAndUnaddressedIncidents(t *testing.T) {
	incidentID := int64(101)
	for _, tc := range []struct {
		name       string
		report     *DryRunReport
		incidentID *int64
		options    GuardOptions
		wantVIP    bool
		wantRisk   bool
	}{
		{name: "missing report"},
		{name: "empty report", report: &DryRunReport{}, wantVIP: true},
		{
			name: "VIP regression", wantRisk: true,
			report: &DryRunReport{BlockedCount: 1, Items: []DryRunItem{
				{CallID: 101, Tier: "VIP", BeforeDecision: "ALLOWED", PolicyDecision: "BLOCKED_REMOTE_CONFIG"},
			}},
		},
		{
			name: "custom protected tier", options: GuardOptions{ProtectedTiers: []string{" enterprise "}}, wantRisk: true,
			report: &DryRunReport{BlockedCount: 1, Items: []DryRunItem{
				{CallID: 101, Tier: "enterprise", BeforeDecision: "ALLOWED", PolicyDecision: "BLOCKED_REMOTE_CONFIG"},
			}},
		},
		{
			name: "unrelated block does not address incident", incidentID: &incidentID, wantVIP: true,
			report: &DryRunReport{BlockedCount: 1, Items: []DryRunItem{
				{CallID: 101, Tier: "standard", BeforeDecision: "ALLOWED", PolicyDecision: "ALLOWED"},
				{CallID: 102, Tier: "standard", BeforeDecision: "ALLOWED", PolicyDecision: "BLOCKED_REMOTE_CONFIG"},
			}},
		},
		{
			name: "target incident blocked", incidentID: &incidentID, wantVIP: true, wantRisk: true,
			report: &DryRunReport{BlockedCount: 1, Items: []DryRunItem{
				{CallID: 101, Tier: "standard", BeforeDecision: "ALLOWED", PolicyDecision: "BLOCKED_REMOTE_CONFIG"},
			}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checks := EvaluateReviewChecks(tc.report, nil, tc.incidentID, tc.options)
			for name, want := range map[string]bool{"no_vip_regressions": tc.wantVIP, "addresses_target_risk": tc.wantRisk} {
				if got := findGuardCheck(t, checks, name); got.Passed != want {
					t.Fatalf("%s = %+v, want passed=%v", name, got, want)
				}
			}
		})
	}
}
