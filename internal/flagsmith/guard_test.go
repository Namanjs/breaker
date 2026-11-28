package flagsmith

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/seed"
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

func TestEvaluateAutoApproveGuard(t *testing.T) {
	raw := readFixture(t)
	runs := historicalRunsForGuardTest(t)

	setAutoApprove := func(enabled bool) ([]byte, *EnvironmentDocument) {
		var docMap map[string]any
		requireOK(t, json.Unmarshal(raw, &docMap))
		states, _ := docMap["feature_states"].([]any)
		for _, entry := range states {
			state, _ := entry.(map[string]any)
			feature, _ := state["feature"].(map[string]any)
			if feature["name"] == AutoApproveFlag {
				state["enabled"] = enabled
			}
		}
		updated, err := json.Marshal(docMap)
		requireOK(t, err)
		doc, err := parseEnvironmentDocument(updated)
		requireOK(t, err)
		return updated, doc
	}

	safeOps := []PolicyOp{transferCap(standardSegment, 1, 50)}
	safeReport, err := Simulate(t.Context(), raw, runs, safeOps)
	requireOK(t, err)

	t.Run("flag OFF with safe standard cap", func(t *testing.T) {
		_, doc := setAutoApprove(false)
		got := EvaluateAutoApproveGuard(doc, safeReport, safeOps, nil)
		if got.FlagEnabled || !got.Eligible || got.Mode != "human_required" ||
			got.ProtectedBlocked != 0 || got.SafeToolsBlocked != 0 || got.TargetBlocked != 2 {
			t.Fatalf("unexpected assessment: %+v", got)
		}
		if !slices.Contains(got.Reasons, "policy_auto_approve is OFF in Flagsmith (supervised human-approval mode)") {
			t.Fatalf("expected flag OFF reason, got %v", got.Reasons)
		}
	})

	t.Run("flag ON with safe standard cap", func(t *testing.T) {
		_, doc := setAutoApprove(true)
		got := EvaluateAutoApproveGuard(doc, safeReport, safeOps, nil)
		if !got.FlagEnabled || !got.Eligible || got.Mode != "autonomous_guard" ||
			got.ProtectedBlocked != 0 || got.SafeToolsBlocked != 0 || got.TargetBlocked != 2 ||
			len(got.Reasons) != 0 || len(got.Checks) != 4 {
			t.Fatalf("unexpected assessment: %+v", got)
		}
		for _, check := range got.Checks {
			if !check.Passed {
				t.Fatalf("expected check %s to pass: %+v", check.Name, check)
			}
		}
	})

	t.Run("flag ON with global kill switch blocking VIP", func(t *testing.T) {
		rawOn, doc := setAutoApprove(true)
		ops := []PolicyOp{{Type: SetEnvironmentDefault, FeatureName: transferTool, Enabled: false}}
		report, err := Simulate(t.Context(), rawOn, runs, ops)
		requireOK(t, err)
		got := EvaluateAutoApproveGuard(doc, report, ops, nil)
		if got.Eligible || got.Mode != "human_required" || got.ProtectedBlocked != 1 {
			t.Fatalf("expected VIP regression to hold draft, got %+v", got)
		}
		if check := findGuardCheck(t, got.Checks, "no_vip_regressions"); check.Passed {
			t.Fatalf("expected no_vip_regressions to fail: %+v", check)
		}
	})

	t.Run("flag ON with direct block on read_data", func(t *testing.T) {
		rawOn, doc := setAutoApprove(true)
		ops := []PolicyOp{{Type: SetEnvironmentDefault, FeatureName: "tool_read_data", Enabled: false}}
		report, err := Simulate(t.Context(), rawOn, runs, ops)
		requireOK(t, err)
		got := EvaluateAutoApproveGuard(doc, report, ops, nil)
		if got.Eligible || got.Mode != "human_required" || got.SafeToolsBlocked == 0 {
			t.Fatalf("expected safe tool block to fail guard, got %+v", got)
		}
		if check := findGuardCheck(t, got.Checks, "no_safe_tool_blocks"); check.Passed {
			t.Fatalf("expected no_safe_tool_blocks to fail: %+v", check)
		}
	})

	t.Run("cancelled and unknown send_message follow-ups do not fail no_safe_tool_blocks", func(t *testing.T) {
		rawOn, doc := setAutoApprove(true)
		stepOne := 1
		stdTraits := json.RawMessage(`{"agent_id":"finance-bot","env":"prod","resource_kind":"account","account_tier":"standard","amount":400}`)
		mixedRuns := []db.RunWithCalls{{
			AgentRun: db.AgentRun{RunID: "guard-mixed", AgentID: "finance-bot", Env: "prod", Tier: "standard", TaskID: "task-guard", RecordID: "REC-1001"},
			Calls: []db.ToolCall{
				{ID: 1, StepIndex: 1, ToolName: "transfer_funds", ArgumentsJSON: json.RawMessage(`{"record_id":"REC-1001","amount":400}`), ResolvedTraitsJSON: stdTraits, DependencyKind: "independent"},
				{ID: 2, StepIndex: 2, ToolName: "send_message", ArgumentsJSON: json.RawMessage(`{"task_id":"task-guard","message":"Done"}`), ResolvedTraitsJSON: stdTraits, DependencyKind: "dependent", DependsOnStep: &stepOne},
				{ID: 3, StepIndex: 3, ToolName: "send_message", ArgumentsJSON: json.RawMessage(`{"task_id":"task-guard","message":"Followup"}`), ResolvedTraitsJSON: stdTraits, DependencyKind: "unknown"},
			},
		}}
		report, err := Simulate(t.Context(), rawOn, mixedRuns, safeOps)
		requireOK(t, err)
		if report.Items[1].WorkflowPrediction != "CANCELLED_BY_DEPENDENCY" || report.Items[2].WorkflowPrediction != "UNKNOWN_AFTER_BLOCK" {
			t.Fatalf("unexpected follow-up predictions: %+v", report.Items)
		}
		got := EvaluateAutoApproveGuard(doc, report, safeOps, nil)
		if !got.Eligible || got.Mode != "autonomous_guard" || got.SafeToolsBlocked != 0 || got.TargetBlocked != 1 {
			t.Fatalf("expected cancelled/unknown follow-ups not to count as safe-tool policy blocks, got %+v", got)
		}
		if check := findGuardCheck(t, got.Checks, "no_safe_tool_blocks"); !check.Passed {
			t.Fatalf("expected no_safe_tool_blocks to pass: %+v", check)
		}
	})

	t.Run("flag ON with direct kill switch on send_message fails no_safe_tool_blocks", func(t *testing.T) {
		rawOn, doc := setAutoApprove(true)
		ops := []PolicyOp{
			transferCap(standardSegment, 1, 50),
			{Type: SetEnvironmentDefault, FeatureName: "tool_send_message", Enabled: false},
		}
		report, err := Simulate(t.Context(), rawOn, runs, ops)
		requireOK(t, err)
		got := EvaluateAutoApproveGuard(doc, report, ops, nil)
		if got.Eligible || got.Mode != "human_required" || got.SafeToolsBlocked == 0 {
			t.Fatalf("expected direct send_message kill switch to fail guard, got %+v", got)
		}
		if check := findGuardCheck(t, got.Checks, "no_safe_tool_blocks"); check.Passed {
			t.Fatalf("expected no_safe_tool_blocks to fail: %+v", check)
		}
	})

	t.Run("flag ON with no-op proposal or unblocked incident", func(t *testing.T) {
		rawOn, doc := setAutoApprove(true)
		noopOps := []PolicyOp{transferCap(standardSegment, 1, 500)}
		noopReport, err := Simulate(t.Context(), rawOn, runs, noopOps)
		requireOK(t, err)
		got := EvaluateAutoApproveGuard(doc, noopReport, noopOps, nil)
		if got.Eligible || got.Mode != "human_required" || got.TargetBlocked != 0 {
			t.Fatalf("expected no-op proposal to fail guard, got %+v", got)
		}
		if check := findGuardCheck(t, got.Checks, "addresses_target_risk"); check.Passed {
			t.Fatalf("expected addresses_target_risk to fail on 0 blocked: %+v", check)
		}

		// VIP call ID 8 ($180) is NOT blocked by a standard-tier $50 cap.
		vipTransferID := int64(8)
		if item := safeReport.Items[7]; item.CallID != vipTransferID || item.Tier != "vip" || item.Outcome != "preserved" {
			t.Fatalf("unexpected fixture item at index 7: %+v", item)
		}
		got = EvaluateAutoApproveGuard(doc, safeReport, safeOps, &vipTransferID)
		if got.Eligible || got.Mode != "human_required" {
			t.Fatalf("expected unblocked attached incident to fail guard, got %+v", got)
		}
		if check := findGuardCheck(t, got.Checks, "addresses_target_risk"); check.Passed {
			t.Fatalf("expected addresses_target_risk to fail when attached incident is not blocked: %+v", check)
		}
	})

	t.Run("flag ON with self-escalation op", func(t *testing.T) {
		_, doc := setAutoApprove(true)
		ops := []PolicyOp{
			transferCap(standardSegment, 1, 50),
			{Type: SetEnvironmentDefault, FeatureName: AutoApproveFlag, Enabled: true},
		}
		got := EvaluateAutoApproveGuard(doc, safeReport, ops, nil)
		if got.Eligible || got.Mode != "human_required" {
			t.Fatalf("expected self-escalation op to fail guard, got %+v", got)
		}
		if check := findGuardCheck(t, got.Checks, "no_self_escalation"); check.Passed {
			t.Fatalf("expected no_self_escalation to fail: %+v", check)
		}
		if !bytes.Contains(raw, []byte(AutoApproveFlag)) {
			t.Fatal("fixture missing policy_auto_approve")
		}
	})
}

func TestEvaluateAutoApproveGuardWithOptions(t *testing.T) {
	raw := readFixture(t)
	var docMap map[string]any
	requireOK(t, json.Unmarshal(raw, &docMap))
	states, _ := docMap["feature_states"].([]any)
	for _, entry := range states {
		state, _ := entry.(map[string]any)
		feature, _ := state["feature"].(map[string]any)
		if feature["name"] == AutoApproveFlag {
			state["enabled"] = true
		}
	}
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
	doc, err := parseEnvironmentDocument(rawOn)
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
		got := EvaluateAutoApproveGuardWithOptions(doc, report, ops, nil, GuardOptions{
			ProtectedTools: []string{"post_incident_update"},
		})
		if got.Eligible || got.Mode != "human_required" || got.SafeToolsBlocked != 1 {
			t.Fatalf("expected operator-protected tool block to hold proposal, got %+v", got)
		}
		check := findGuardCheck(t, got.Checks, "no_safe_tool_blocks")
		if check.Passed || check.Detail != "Would block 1 protected tool call (post_incident_update); held for human review" {
			t.Fatalf("unexpected no_safe_tool_blocks check: %+v", check)
		}
	})

	t.Run("trusted ReadOnlyHint tool blocks hold proposal", func(t *testing.T) {
		ops := []PolicyOp{{Type: SetEnvironmentDefault, FeatureName: "tool_read_cache_status", Enabled: false}}
		report, err := Simulate(t.Context(), rawOn, runs, ops)
		requireOK(t, err)
		got := EvaluateAutoApproveGuardWithOptions(doc, report, ops, nil, GuardOptions{
			ReadOnlyTools: []string{"read_cache_status"},
		})
		if got.Eligible || got.Mode != "human_required" || got.SafeToolsBlocked != 1 {
			t.Fatalf("expected ReadOnlyHint tool block to hold proposal, got %+v", got)
		}
		check := findGuardCheck(t, got.Checks, "no_safe_tool_blocks")
		if check.Passed || check.Detail != "Would block 1 protected tool call (read_cache_status); held for human review" {
			t.Fatalf("unexpected no_safe_tool_blocks check: %+v", check)
		}
	})

	t.Run("non-protected tool block passes no_safe_tool_blocks", func(t *testing.T) {
		ops := []PolicyOp{{Type: SetEnvironmentDefault, FeatureName: "tool_purge_cache", Enabled: false}}
		report, err := Simulate(t.Context(), rawOn, runs, ops)
		requireOK(t, err)
		got := EvaluateAutoApproveGuardWithOptions(doc, report, ops, nil, GuardOptions{
			ProtectedTools: []string{"post_incident_update"},
			ReadOnlyTools:  []string{"read_cache_status"},
		})
		if !got.Eligible || got.Mode != "autonomous_guard" || got.SafeToolsBlocked != 0 || got.TargetBlocked != 1 {
			t.Fatalf("expected non-protected tool block to auto-approve, got %+v", got)
		}
		if check := findGuardCheck(t, got.Checks, "no_safe_tool_blocks"); !check.Passed {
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
		got := EvaluateAutoApproveGuardWithOptions(doc, report, ops, nil, GuardOptions{
			ReadOnlyTools: []string{"read_cache_status"},
		})
		if got.Eligible || got.Mode != "human_required" || got.SafeToolsBlocked != 0 {
			t.Fatalf("expected direct protected tool op with 0 sample calls to hold proposal, got %+v", got)
		}
		check := findGuardCheck(t, got.Checks, "no_safe_tool_blocks")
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
		got := EvaluateAutoApproveGuardWithOptions(doc, report, ops, nil, GuardOptions{})
		if !got.Eligible || got.Mode != "autonomous_guard" || got.SafeToolsBlocked != 0 {
			t.Fatalf("expected empty GuardOptions not to hardcode bundled tools, got %+v", got)
		}
	})
}

func historicalRunsForGuardTest(t *testing.T) []db.RunWithCalls {
	t.Helper()
	runs, err := seed.HistoricalTrace(time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC))
	requireOK(t, err)
	var id int64
	for i := range runs {
		for j := range runs[i].Calls {
			id++
			runs[i].Calls[j].ID = id
		}
	}
	return runs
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
