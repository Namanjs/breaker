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
