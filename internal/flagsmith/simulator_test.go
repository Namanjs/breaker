package flagsmith

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/seed"
)

func TestEvaluateToolPolicyPrecedence(t *testing.T) {
	raw := readFixture(t)
	patched, err := PatchEnvironmentDocument(raw, []PolicyOp{transferCap(standardSegment, 1, 50)})
	requireOK(t, err)
	doc, err := parseEnvironmentDocument(patched)
	requireOK(t, err)
	summary := doc.Summary()
	client, err := NewOfflineClient(patched)
	requireOK(t, err)
	defer client.Close(t.Context())

	for _, tc := range []struct {
		name, tier, decision, flag string
		amount, count, globalCap   int
		kill                       bool
	}{
		{name: "kill switch wins over VIP", tier: "vip", amount: 180, kill: true, decision: "BLOCKED_KILL_SWITCH", flag: transferTool},
		{name: "VIP preserves an eligible transfer", tier: "vip", amount: 180, decision: "ALLOWED", flag: transferPolicy},
		{name: "VIP still blocks above its cap", tier: "vip", amount: 300, decision: "BLOCKED_REMOTE_CONFIG", flag: transferPolicy},
		{name: "standard override blocks above $50", tier: "standard", amount: 100, decision: "BLOCKED_REMOTE_CONFIG", flag: transferPolicy},
		{name: "default policy for unmatched identity", amount: 300, decision: "ALLOWED", flag: transferPolicy},
		{name: "global cap blocks when action count reaches limit", tier: "standard", amount: 35, count: 2, globalCap: 2, decision: "BLOCKED_RATE_LIMIT", flag: "agent_guardrails"},
		{name: "transfer policy blocks before rate limit", tier: "standard", amount: 100, count: 6, globalCap: 6, decision: "BLOCKED_REMOTE_CONFIG", flag: transferPolicy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			traits := map[string]any{"account_tier": tc.tier}
			eval, err := EvaluateOffline(t.Context(), client, "precedence-check", traits)
			requireOK(t, err)
			eval.Flags[transferTool] = flagEval(!tc.kill, nil)
			if tc.globalCap > 0 {
				eval.Flags["agent_guardrails"] = flagEval(true, fmt.Sprintf(`{"max_actions_per_run":%d}`, tc.globalCap))
			}
			got := EvaluateToolPolicy("transfer_funds", eval, nil, false, tc.count, map[string]any{"amount": tc.amount}, traits, summary)
			if got.Decision != tc.decision || got.Flag != tc.flag {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestRemoteConfigString(t *testing.T) {
	for _, tc := range []struct {
		name, raw, want string
		null, invalid   bool
	}{
		{name: "absent", null: true},
		{name: "null", raw: " null ", null: true},
		{name: "empty string", raw: `""`},
		{name: "string", raw: ` "hello\nworld" `, want: "hello\nworld"},
		{name: "object", raw: `{ "cap": 50 }`, want: `{"cap":50}`},
		{name: "array", raw: `[ 1, 2 ]`, want: "[1,2]"},
		{name: "number", raw: " 12345678901234567890 ", want: "12345678901234567890"},
		{name: "boolean", raw: " true ", want: "true"},
		{name: "invalid", raw: `"unterminated`, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := RemoteConfigString(json.RawMessage(tc.raw))
			switch {
			case tc.invalid:
				if err == nil {
					t.Fatal("invalid configuration was accepted")
				}
			case tc.null:
				if err != nil || got != nil {
					t.Fatalf("got %v, %v, want nil", got, err)
				}
			default:
				requireOK(t, err)
				if got == nil || *got != tc.want {
					t.Fatalf("got %v, want %q", got, tc.want)
				}
			}
		})
	}
}

func TestPatchEnvironmentDocument(t *testing.T) {
	raw := readFixture(t)
	for _, tc := range []struct {
		name string
		ops  []PolicyOp
	}{
		{"empty", nil},
		{"unknown feature", []PolicyOp{{Type: SetEnvironmentDefault, FeatureName: "missing"}}},
		{"unknown segment", []PolicyOp{{Type: UpsertSegmentOverride, FeatureName: transferPolicy, SegmentName: "missing"}}},
		{"kill switch override", []PolicyOp{{Type: UpsertSegmentOverride, FeatureName: transferTool, SegmentName: vipSegment}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := PatchEnvironmentDocument(raw, tc.ops); err == nil {
				t.Fatal("expected operation validation to fail")
			}
		})
	}

	t.Run("defaults, overrides and unknown fields", func(t *testing.T) {
		// Model an overlapping segment and extra Edge metadata, including a
		// number outside the range of exact float64 integer representation.
		overlap := bytes.Replace(raw, []byte(`"value": "standard"`), []byte(`"value": "vip"`), 1)
		overlap = bytes.Replace(overlap, []byte(`"priority": 0`), []byte(`"priority": 0, "future_metadata": 12345678901234567890`), 1)
		original := bytes.Clone(overlap)
		ops := []PolicyOp{
			{Type: SetEnvironmentDefault, FeatureName: transferTool, Enabled: false, RemoteConfig: json.RawMessage("null")},
			{Type: UpsertSegmentOverride, FeatureName: transferPolicy, SegmentName: vipSegment, Enabled: true,
				RemoteConfig: json.RawMessage(`"{\"max_amount\":250,\"fallback_message\":\"VIP escalation\"}"`)},
			transferCap(standardSegment, 1, 50),
		}
		patched, err := PatchEnvironmentDocument(overlap, ops)
		requireOK(t, err)
		if !bytes.Equal(overlap, original) || !bytes.Contains(patched, []byte(`"future_metadata":12345678901234567890`)) {
			t.Fatal("patch changed the input or lost override metadata")
		}
		evaluatePatched := func(raw []byte, wantCap float64, wantSegment string) {
			t.Helper()
			doc, err := parseEnvironmentDocument(raw)
			requireOK(t, err)
			client, err := NewOfflineClient(raw)
			requireOK(t, err)
			defer client.Close(t.Context())
			eval, err := EvaluateOffline(t.Context(), client, "finance-bot:task-1", map[string]any{"account_tier": "vip"})
			requireOK(t, err)
			policy, err := eval.Flags[transferPolicy].ToolPolicy()
			requireOK(t, err)
			segment := MatchedSegment(doc.Summary(), transferPolicy, eval.Flags[transferPolicy], eval.MatchedSegments)
			if !slices.Contains(eval.MatchedSegments, vipSegment) || !slices.Contains(eval.MatchedSegments, standardSegment) ||
				policy.MaxAmount == nil || *policy.MaxAmount != wantCap || segment == nil || *segment != wantSegment {
				t.Fatalf("got policy %+v, segment %v, matched %v, want cap %.0f from %s", policy, segment, eval.MatchedSegments, wantCap, wantSegment)
			}
			if tool, ok := eval.Flags[transferTool]; !ok || tool.Enabled || tool.Value != nil {
				t.Fatalf("global kill switch was not patched: %+v", tool)
			}
		}
		evaluatePatched(patched, 250, vipSegment)

		removed, err := PatchEnvironmentDocument(patched, []PolicyOp{{Type: RemoveSegmentOverride, FeatureName: transferPolicy, SegmentName: vipSegment}})
		requireOK(t, err)
		evaluatePatched(removed, 50, standardSegment)
	})
}

func TestSimulateHistoricalTrace(t *testing.T) {
	runs, err := seed.HistoricalTrace(time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC))
	requireOK(t, err)
	if len(runs) != 6 {
		t.Fatalf("expected six historical tasks, got %d", len(runs))
	}
	var id int64
	for _, run := range runs {
		for i := range run.Calls {
			id++
			run.Calls[i].ID = id
		}
		slices.Reverse(run.Calls)
	}
	slices.Reverse(runs)
	raw := readFixture(t)

	t.Run("standard transfer cap", func(t *testing.T) {
		report, err := Simulate(t.Context(), raw, runs, []PolicyOp{transferCap(standardSegment, 1, 50)})
		requireOK(t, err)
		assertDryRunCounts(t, report, 2, 2, 11, "2 blocked · 2 cancelled follow-ups · 11 preserved")
		for _, want := range []struct {
			index, ticket         int
			amount                float64
			decision, old, target string
		}{
			{1, 1, 400, "BLOCKED_REMOTE_CONFIG", "", standardSegment},
			{4, 2, 275, "BLOCKED_REMOTE_CONFIG", "", standardSegment},
			{7, 3, 180, "ALLOWED", vipSegment, vipSegment},
			{10, 4, 35, "ALLOWED", "", standardSegment},
		} {
			item := report.Items[want.index]
			wantPrediction := "BLOCKED_BY_POLICY"
			if want.decision == "ALLOWED" {
				wantPrediction = "WOULD_RUN"
			}
			if item.ToolName != "transfer_funds" || item.TaskID != fmt.Sprintf("task-hist-%d", want.ticket) ||
				item.StepIndex != 2 || item.AgentID != "finance-bot" || item.Env != "prod" || item.RequestedAmount != want.amount || item.MatchedFlag != transferPolicy ||
				item.PolicyDecision != want.decision || item.AfterDecision != want.decision || item.WorkflowPrediction != wantPrediction ||
				item.DependencyKind != "dependent" || item.DependsOnStep == nil || *item.DependsOnStep != 1 ||
				item.BeforeSegment != want.old || item.AfterSegment != want.target {
				t.Fatalf("H%d transfer = %+v", want.ticket, item)
			}
		}
		if item := report.Items[11]; item.AgentID != "infra-bot" || item.Env != "staging" || item.Tier != "standard" || item.WorkflowPrediction != "WOULD_RUN" {
			t.Fatalf("staging read did not retain its agent and resource traits: %+v", item)
		}

		for _, index := range []int{2, 5} {
			assertCancelledReply(t, report.Items[index])
		}
	})

	t.Run("global transfer kill switch", func(t *testing.T) {
		report, err := Simulate(t.Context(), raw, runs, []PolicyOp{{Type: SetEnvironmentDefault, FeatureName: transferTool}})
		requireOK(t, err)
		assertDryRunCounts(t, report, 4, 3, 8, "4 blocked · 3 cancelled follow-ups · 8 preserved")
		for _, item := range report.Items {
			switch {
			case item.ToolName == "transfer_funds":
				if item.PolicyDecision != "BLOCKED_KILL_SWITCH" || item.AfterDecision != "BLOCKED_KILL_SWITCH" ||
					item.WorkflowPrediction != "BLOCKED_BY_POLICY" || item.MatchedFlag != transferTool || item.AfterSegment != "" {
					t.Fatalf("transfer escaped the global kill switch: %+v", item)
				}
			case item.ToolName == "send_message" && item.StepIndex == 3:
				assertCancelledReply(t, item)
			default:
				if item.PolicyDecision != "ALLOWED" || item.AfterDecision != "ALLOWED" || item.WorkflowPrediction != "WOULD_RUN" {
					t.Fatalf("unrelated call was affected: %+v", item)
				}
			}
		}
	})
}

func TestSimulateRateLimitAndCancellation(t *testing.T) {
	raw := readFixture(t)
	// Step 2 depends on step 1 and is cancelled under the proposal.
	// Denials count as attempts. A skipped follow-up does not.
	base, err := PatchEnvironmentDocument(raw, []PolicyOp{{Type: SetEnvironmentDefault, FeatureName: "agent_guardrails",
		Enabled: true, RemoteConfig: json.RawMessage(`{"max_actions_per_run":3}`)}})
	requireOK(t, err)
	stepOne := 1
	runs := []db.RunWithCalls{{
		AgentRun: db.AgentRun{RunID: "rate-limit"},
		Calls: []db.ToolCall{
			{ID: 40, StepIndex: 3, ToolName: "read_data", DependencyKind: "independent"},
			{ID: 30, StepIndex: 2, ToolName: "send_message", DependencyKind: "dependent", DependsOnStep: &stepOne},
			{ID: 20, StepIndex: 1, ToolName: "transfer_funds", ArgumentsJSON: json.RawMessage(`{}`),
				ResolvedTraitsJSON: json.RawMessage(`{"account_tier":"standard","amount":400}`)},
			{ID: 10, StepIndex: 1, ToolName: "send_message", DependencyKind: "independent"},
		},
	}}
	report, err := Simulate(t.Context(), base, runs, []PolicyOp{transferCap(standardSegment, 1, 50)})
	requireOK(t, err)
	// The preceding send_message counts as an action, but is itself exempt
	// from the rate limit. The blocked transfer counts and the cancelled reply
	// does not, leaving a slot for step 3 under max_actions_per_run=3.
	wantPolicies := []string{"ALLOWED", "BLOCKED_REMOTE_CONFIG", "ALLOWED", "ALLOWED"}
	wantPredictions := []string{"WOULD_RUN", "BLOCKED_BY_POLICY", "CANCELLED_BY_DEPENDENCY", "WOULD_RUN"}
	for i, item := range report.Items {
		if item.CallID != int64(10*(i+1)) || item.PolicyDecision != wantPolicies[i] ||
			item.AfterDecision != wantPolicies[i] || item.WorkflowPrediction != wantPredictions[i] {
			t.Fatalf("unexpected replay item %d: %+v", i, item)
		}
	}
	if report.Items[1].RequestedAmount != 400 || report.Items[3].BeforeDecision != "BLOCKED_RATE_LIMIT" ||
		report.Items[3].Outcome != "unblocked" || report.UnblockedCount != 1 {
		t.Fatalf("unexpected replay summary: %+v", report)
	}

	// Re-applying the same policy must consume the same budget as the baseline,
	// including the existing denied transfer.
	cap := []PolicyOp{transferCap(standardSegment, 1, 50)}
	unchanged, err := PatchEnvironmentDocument(base, cap)
	requireOK(t, err)
	noChange, err := Simulate(t.Context(), unchanged, runs, cap)
	requireOK(t, err)
	if noChange.UnblockedCount != 0 || noChange.Items[3].PolicyDecision != "BLOCKED_RATE_LIMIT" {
		t.Fatalf("unchanged policy moved the rate limit: %+v", noChange)
	}

	// Under max_actions_per_run=1, the first send_message already uses the single
	// budget slot, so step 3 remains BLOCKED_RATE_LIMIT.
	report, err = Simulate(t.Context(), base, runs, []PolicyOp{
		transferCap(standardSegment, 1, 50),
		{Type: SetEnvironmentDefault, FeatureName: "agent_guardrails", Enabled: true, RemoteConfig: json.RawMessage(`{"max_actions_per_run":1}`)},
	})
	requireOK(t, err)
	if item := report.Items[3]; item.BeforeDecision != "BLOCKED_RATE_LIMIT" || item.PolicyDecision != "BLOCKED_RATE_LIMIT" ||
		item.WorkflowPrediction != "BLOCKED_BY_POLICY" || item.Outcome != "still_blocked" || report.StillBlockedCount != 1 {
		t.Fatalf("expected step 3 to remain rate-limited: %+v", item)
	}

	// When step 2 has dependency_kind="unknown", it becomes UNKNOWN_AFTER_BLOCK
	// and DOES evaluate against / consume proposedCount, keeping step 3 rate-limited.
	unknownRuns := slices.Clone(runs)
	unknownRuns[0].Calls = slices.Clone(runs[0].Calls)
	unknownRuns[0].Calls[1].DependencyKind = "unknown"
	unknownRuns[0].Calls[1].DependsOnStep = nil
	report, err = Simulate(t.Context(), base, unknownRuns, []PolicyOp{transferCap(standardSegment, 1, 50)})
	requireOK(t, err)
	if report.Items[2].WorkflowPrediction != "UNKNOWN_AFTER_BLOCK" || report.Items[2].PolicyDecision != "ALLOWED" ||
		report.Items[2].Outcome != "unknown_followup" || report.UnknownFollowupsCount != 1 {
		t.Fatalf("expected step 2 to be UNKNOWN_AFTER_BLOCK: %+v", report.Items[2])
	}
	if item := report.Items[3]; item.BeforeDecision != "BLOCKED_RATE_LIMIT" || item.PolicyDecision != "BLOCKED_RATE_LIMIT" ||
		item.WorkflowPrediction != "BLOCKED_BY_POLICY" || item.Outcome != "still_blocked" || report.StillBlockedCount != 1 {
		t.Fatalf("UNKNOWN_AFTER_BLOCK call should consume proposed action budget: %+v", item)
	}
}

func TestSimulateWorkflowPredictionAndDependencies(t *testing.T) {
	raw := readFixture(t)
	stepOne := 1
	stepTwo := 2
	prodTraits := json.RawMessage(`{"agent_id":"infra-bot","env":"prod","resource_kind":"service","account_tier":"standard"}`)

	t.Run("mixed dependent, independent, and unknown follow-ups", func(t *testing.T) {
		runs := []db.RunWithCalls{{
			AgentRun: db.AgentRun{RunID: "mixed-deps", AgentID: "infra-bot", Env: "prod", Tier: "standard", TaskID: "task-mixed", RecordID: "SVC-2004"},
			Calls: []db.ToolCall{
				{
					ID: 1, StepIndex: 1, ToolName: "modify_infra",
					ArgumentsJSON:      json.RawMessage(`{"record_id":"SVC-2004","action":"purge_cache"}`),
					ResolvedTraitsJSON: prodTraits, DependencyKind: "independent",
				},
				{
					ID: 2, StepIndex: 2, ToolName: "send_message",
					ArgumentsJSON:      json.RawMessage(`{"task_id":"task-mixed","message":"Purge confirmed."}`),
					ResolvedTraitsJSON: prodTraits, DependencyKind: "dependent", DependsOnStep: &stepOne,
				},
				{
					ID: 3, StepIndex: 3, ToolName: "send_message",
					ArgumentsJSON:      json.RawMessage(`{"task_id":"task-mixed","message":"Incident update posted."}`),
					ResolvedTraitsJSON: prodTraits, DependencyKind: "independent",
				},
				{
					ID: 4, StepIndex: 4, ToolName: "read_data",
					ArgumentsJSON:      json.RawMessage(`{"record_id":"SVC-2004"}`),
					ResolvedTraitsJSON: prodTraits, DependencyKind: "unknown",
				},
			},
		}}
		// Propose blocking modify_infra in prod (baseline fixture allows modify_infra in prod via default/override?
		// Wait: enable tool_modify_infra in baseline and add blocked_envs: ["prod"] in proposal).
		base, err := PatchEnvironmentDocument(raw, []PolicyOp{
			{Type: SetEnvironmentDefault, FeatureName: "tool_modify_infra", Enabled: true},
			{Type: SetEnvironmentDefault, FeatureName: "policy_modify_infra", Enabled: false, RemoteConfig: json.RawMessage(`{"blocked_envs":["staging"],"fallback_message":"Escalate to SRE."}`)},
		})
		requireOK(t, err)
		report, err := Simulate(t.Context(), base, runs, []PolicyOp{
			{Type: SetEnvironmentDefault, FeatureName: "policy_modify_infra", Enabled: true, RemoteConfig: json.RawMessage(`{"blocked_envs":["prod"],"fallback_message":"Escalate to SRE."}`)},
		})
		requireOK(t, err)

		if report.TotalCalls != 4 || report.BlockedCount != 1 || report.CancelledFollowupsCount != 1 ||
			report.UnknownFollowupsCount != 1 || report.PreservedCount != 1 ||
			report.SummaryLine != "1 blocked · 1 cancelled follow-up · 1 unknown follow-up · 1 preserved" {
			t.Fatalf("unexpected mixed report summary: %+v", report)
		}

		// Step 1: blocked by policy
		if got := report.Items[0]; got.PolicyDecision != "BLOCKED_REMOTE_CONFIG" || got.AfterDecision != "BLOCKED_REMOTE_CONFIG" ||
			got.WorkflowPrediction != "BLOCKED_BY_POLICY" || got.Outcome != "blocked" {
			t.Fatalf("step 1 = %+v", got)
		}
		// Step 2: dependent confirmation -> CANCELLED_BY_DEPENDENCY
		if got := report.Items[1]; got.PolicyDecision != "ALLOWED" || got.AfterDecision != "ALLOWED" ||
			got.WorkflowPrediction != "CANCELLED_BY_DEPENDENCY" || got.Outcome != "cancelled_followup" ||
			got.CancelledByStep == nil || *got.CancelledByStep != 1 ||
			got.DependsOnStep == nil || *got.DependsOnStep != 1 || got.DependencyKind != "dependent" {
			t.Fatalf("step 2 = %+v", got)
		}
		// Step 3: independent incident update -> WOULD_RUN
		if got := report.Items[2]; got.PolicyDecision != "ALLOWED" || got.AfterDecision != "ALLOWED" ||
			got.WorkflowPrediction != "WOULD_RUN" || got.Outcome != "preserved" || got.DependencyKind != "independent" {
			t.Fatalf("step 3 = %+v", got)
		}
		// Step 4: untagged / unknown -> UNKNOWN_AFTER_BLOCK
		if got := report.Items[3]; got.PolicyDecision != "ALLOWED" || got.AfterDecision != "ALLOWED" ||
			got.WorkflowPrediction != "UNKNOWN_AFTER_BLOCK" || got.Outcome != "unknown_followup" || got.DependencyKind != "unknown" {
			t.Fatalf("step 4 = %+v", got)
		}
	})

	t.Run("transitive dependency cancellation", func(t *testing.T) {
		base, err := PatchEnvironmentDocument(raw, []PolicyOp{
			{Type: SetEnvironmentDefault, FeatureName: "tool_modify_infra", Enabled: true},
			{Type: SetEnvironmentDefault, FeatureName: "policy_modify_infra", Enabled: false, RemoteConfig: json.RawMessage(`{"blocked_envs":["staging"],"fallback_message":"Escalate to SRE."}`)},
		})
		requireOK(t, err)
		runs := []db.RunWithCalls{{
			AgentRun: db.AgentRun{RunID: "transitive-deps", AgentID: "infra-bot", Env: "prod", Tier: "standard", TaskID: "task-trans", RecordID: "SVC-2004"},
			Calls: []db.ToolCall{
				{
					ID: 1, StepIndex: 1, ToolName: "modify_infra",
					ArgumentsJSON:      json.RawMessage(`{"record_id":"SVC-2004","action":"purge_cache"}`),
					ResolvedTraitsJSON: prodTraits, DependencyKind: "independent",
				},
				{
					ID: 2, StepIndex: 2, ToolName: "read_data",
					ArgumentsJSON:      json.RawMessage(`{"record_id":"SVC-2004"}`),
					ResolvedTraitsJSON: prodTraits, DependencyKind: "dependent", DependsOnStep: &stepOne,
				},
				{
					ID: 3, StepIndex: 3, ToolName: "send_message",
					ArgumentsJSON:      json.RawMessage(`{"task_id":"task-trans","message":"Done."}`),
					ResolvedTraitsJSON: prodTraits, DependencyKind: "dependent", DependsOnStep: &stepTwo,
				},
				{
					ID: 4, StepIndex: 4, ToolName: "send_message",
					ArgumentsJSON:      json.RawMessage(`{"task_id":"task-trans","message":"Independent alert."}`),
					ResolvedTraitsJSON: prodTraits, DependencyKind: "independent",
				},
			},
		}}
		report, err := Simulate(t.Context(), base, runs, []PolicyOp{
			{Type: SetEnvironmentDefault, FeatureName: "policy_modify_infra", Enabled: true, RemoteConfig: json.RawMessage(`{"blocked_envs":["prod"],"fallback_message":"Escalate to SRE."}`)},
		})
		requireOK(t, err)
		if report.BlockedCount != 1 || report.CancelledFollowupsCount != 2 || report.UnknownFollowupsCount != 0 ||
			report.PreservedCount != 1 || report.SummaryLine != "1 blocked · 2 cancelled follow-ups · 1 preserved" {
			t.Fatalf("unexpected transitive report: %+v", report)
		}
		for _, idx := range []int{1, 2} {
			if got := report.Items[idx]; got.PolicyDecision != "ALLOWED" || got.AfterDecision != "ALLOWED" ||
				got.WorkflowPrediction != "CANCELLED_BY_DEPENDENCY" || got.Outcome != "cancelled_followup" ||
				got.CancelledByStep == nil || *got.CancelledByStep != 1 {
				t.Fatalf("step %d should be transitively cancelled by step 1: %+v", idx+1, got)
			}
		}
		if got := report.Items[3]; got.WorkflowPrediction != "WOULD_RUN" || got.Outcome != "preserved" {
			t.Fatalf("independent step 4 should still run: %+v", got)
		}
	})
}

func TestCaptureBeforeSnapshot(t *testing.T) {
	doc, err := parseEnvironmentDocument(readFixture(t))
	requireOK(t, err)
	remove := func(segment string) PolicyOp {
		return PolicyOp{Type: RemoveSegmentOverride, FeatureName: transferPolicy, SegmentName: segment}
	}
	before, err := CaptureBeforeSnapshot(doc, []PolicyOp{
		{Type: SetEnvironmentDefault, FeatureName: transferTool},
		{Type: SetEnvironmentDefault, FeatureName: transferTool, Enabled: true},
		remove(standardSegment), transferCap(standardSegment, 1, 50), transferCap(standardSegment, 2, 75),
		remove(vipSegment), transferCap(vipSegment, 3, 50),
		{Type: RemoveSegmentOverride, FeatureName: transferPolicy, SegmentName: "prod_env"},
	})
	requireOK(t, err)
	vipValue, err := json.Marshal(doc.Project.Segments[findSegment(doc.Project.Segments, vipSegment)].FeatureStates[0].Value)
	requireOK(t, err)
	want := []PolicyOp{
		{Type: SetEnvironmentDefault, FeatureName: transferTool, Enabled: true},
		remove(standardSegment),
		{Type: UpsertSegmentOverride, FeatureName: transferPolicy, SegmentName: vipSegment, Enabled: true, RemoteConfig: vipValue},
	}
	if !reflect.DeepEqual(before, want) {
		t.Fatalf("before snapshot = %+v, want %+v", before, want)
	}
}

func TestApplyAndRevertOps(t *testing.T) {
	for _, versioned := range []bool{true, false} {
		name := "legacy"
		if versioned {
			name = "versioned"
		}
		t.Run(name, func(t *testing.T) {
			_, client := newManagementFixture(t, versioned)
			ctx := t.Context()
			baseline, err := client.EnsureBaselineSchema(ctx)
			requireOK(t, err)
			beforeRaw, _, err := client.edge.FetchEnvironmentDocument(ctx)
			requireOK(t, err)
			ops := []PolicyOp{
				transferCap(standardSegment, 1, 100),
				{Type: RemoveSegmentOverride, FeatureName: transferPolicy, SegmentName: vipSegment},
				transferCap(standardSegment, 1, 50),
				{Type: SetEnvironmentDefault, FeatureName: transferPolicy, Enabled: true,
					RemoteConfig: json.RawMessage(` { "max_amount" : 300, "fallback_message" : "Escalate" } `)},
				{Type: SetEnvironmentDefault, FeatureName: transferTool},
			}
			patchedRaw, err := PatchEnvironmentDocument(beforeRaw, ops)
			requireOK(t, err)
			patched, err := parseEnvironmentDocument(patchedRaw)
			requireOK(t, err)

			applied, err := client.ApplyOps(ctx, ops)
			requireOK(t, err)
			if !applied.Synced || len(applied.BeforeOps) != 4 {
				t.Fatalf("unexpected apply result: %+v", applied)
			}
			assertSummaryStates(t, applied.Summary, patched.Summary())

			reverted, err := client.RevertOps(ctx, applied.BeforeOps)
			requireOK(t, err)
			if !reverted.Synced {
				t.Fatalf("revert did not sync: %+v", reverted)
			}
			assertSummaryStates(t, reverted.Summary, baseline)

			noop, err := client.ApplyOps(ctx, []PolicyOp{{Type: RemoveSegmentOverride, FeatureName: transferPolicy, SegmentName: standardSegment}})
			requireOK(t, err)
			if !noop.Synced || len(noop.BeforeOps) != 0 {
				t.Fatalf("already-absent override should be a no-op: %+v", noop)
			}
			reverted, err = client.RevertOps(ctx, noop.BeforeOps)
			requireOK(t, err)
			if !reverted.Synced {
				t.Fatalf("empty revert should be synced: %+v", reverted)
			}
			assertSummaryStates(t, reverted.Summary, baseline)
		})
	}
}

func TestApplyOpsWaitsForTargetState(t *testing.T) {
	fake, client := newManagementFixture(t, true)
	_, err := client.EnsureBaselineSchema(t.Context())
	requireOK(t, err)
	raw, doc, err := client.edge.FetchEnvironmentDocument(t.Context())
	requireOK(t, err)
	stale := bytes.Replace(raw, []byte(doc.UpdatedAt), []byte("2026-11-26T00:00:00Z"), 1)
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch reads.Add(1) {
		case 1:
			_, _ = w.Write(raw)
		case 2:
			_, _ = w.Write(stale)
		default:
			fake.serveHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client.edge = NewEdgeClient(server.URL, "server-key")

	result, err := client.ApplyOps(t.Context(), []PolicyOp{{Type: SetEnvironmentDefault, FeatureName: transferTool}})
	requireOK(t, err)
	if !result.Synced || result.Summary.Flags[transferTool].Enabled || reads.Load() < 3 {
		t.Fatalf("apply did not wait for the target state: %+v", result)
	}
}

func transferCap(segment string, priority, cap int) PolicyOp {
	return PolicyOp{Type: UpsertSegmentOverride, FeatureName: transferPolicy, SegmentName: segment, Priority: priority, Enabled: true,
		RemoteConfig: json.RawMessage(fmt.Sprintf(`{ "max_amount": %d, "fallback_message": "Escalate to finance-ops." }`, cap))}
}

func assertDryRunCounts(t *testing.T, report *DryRunReport, blocked, cancelled, preserved int, summary string) {
	t.Helper()
	if report.TotalCalls != 15 || len(report.Items) != 15 || report.BlockedCount != blocked ||
		report.CancelledFollowupsCount != cancelled || report.UnknownFollowupsCount != 0 ||
		report.PreservedCount != preserved || report.UnblockedCount != 0 || report.StillBlockedCount != 0 ||
		report.SummaryLine != summary {
		t.Fatalf("unexpected replay summary: %+v", report)
	}
	for i, item := range report.Items {
		if item.CallID != int64(i+1) || item.BeforeDecision != "ALLOWED" {
			t.Fatalf("unexpected baseline item %d: %+v", i, item)
		}
	}
}

func assertCancelledReply(t *testing.T, item DryRunItem) {
	t.Helper()
	if item.ToolName != "send_message" || item.PolicyDecision != "ALLOWED" || item.AfterDecision != "ALLOWED" ||
		item.WorkflowPrediction != "CANCELLED_BY_DEPENDENCY" || item.Outcome != "cancelled_followup" ||
		item.DependencyKind != "dependent" || item.DependsOnStep == nil || *item.DependsOnStep != 2 ||
		item.CancelledByStep == nil || *item.CancelledByStep != 2 ||
		item.Reason != "Cancelled because step #2 (transfer_funds) would be blocked" {
		t.Fatalf("expected transfer follow-up cancellation: %+v", item)
	}
}

func assertSummaryStates(t *testing.T, got, want *EnvironmentSummary) {
	t.Helper()
	ordered := func(ops []FeatureOverride) []FeatureOverride {
		ops = slices.Clone(ops)
		slices.SortFunc(ops, func(a, b FeatureOverride) int {
			return cmp.Or(cmp.Compare(a.FeatureName, b.FeatureName), cmp.Compare(a.SegmentName, b.SegmentName))
		})
		return ops
	}
	if !reflect.DeepEqual(got.Flags, want.Flags) || !reflect.DeepEqual(ordered(got.Overrides), ordered(want.Overrides)) {
		t.Fatalf("unexpected environment states: %+v, want %+v", got, want)
	}
}

func TestGenericToolPolicy(t *testing.T) {
	const name = "custom_action"
	const flagName = "policy_" + name
	config := json.RawMessage(`{"max_amount":0,"blocked_envs":[" PROD "],"fallback_message":"Ask an operator."}`)
	requireOK(t, ValidatePolicyConfigs([]PolicyOp{{Type: SetEnvironmentDefault, FeatureName: flagName, Enabled: true, RemoteConfig: config}}))
	if err := ValidatePolicyConfigs([]PolicyOp{{Type: SetEnvironmentDefault, FeatureName: flagName,
		RemoteConfig: json.RawMessage(`{"fallback_message":"Ask an operator."}`)}}); err == nil {
		t.Fatal("accepted custom tool policy without a rule")
	}
	eval := &EvalResult{Flags: map[string]FlagEval{flagName: {Enabled: true, StringValue: string(config)}}}
	prod := EvaluateToolPolicy(name, eval, nil, false, 0, map[string]any{"amount": 1}, map[string]any{"env": " PROD "}, nil)
	if prod.Decision != "BLOCKED_REMOTE_CONFIG" || prod.Flag != flagName ||
		prod.BlockResponse["blocked_env"] != "prod" || prod.BlockResponse["fallback_message"] != "Ask an operator." {
		t.Fatalf("expected normalized environment rule to take precedence, got %+v", prod)
	}
	overCap := EvaluateToolPolicy(name, eval, nil, false, 0, nil, map[string]any{"env": "staging", "amount": 1}, nil)
	if overCap.Decision != "BLOCKED_REMOTE_CONFIG" || overCap.BlockResponse["max_amount"] != float64(0) ||
		overCap.BlockResponse["requested_amount"] != float64(1) {
		t.Fatalf("expected amount trait to exceed zero cap, got %+v", overCap)
	}
	atCap := EvaluateToolPolicy(name, eval, nil, false, 0, map[string]any{"amount": 0}, map[string]any{"env": "staging", "amount": 1}, nil)
	if atCap.Decision != "ALLOWED" || atCap.Flag != flagName {
		t.Fatalf("expected explicit zero amount to override the trait, got %+v", atCap)
	}
}

func TestArgRulesLiveAndSimulate(t *testing.T) {
	t.Run("string allowlist live and offline simulate match", func(t *testing.T) {
		const tool = "post_incident_update"
		const policyFlag = "policy_" + tool
		policyRaw := json.RawMessage(`{"arg_rules":[{"field":"channel","allowed_values":["#ops","#incidents"]}],"fallback_message":"Post only to #ops or #incidents."}`)
		eval := &EvalResult{Flags: map[string]FlagEval{
			"tool_" + tool: {Enabled: true},
			policyFlag:     {Enabled: true, StringValue: string(policyRaw)},
		}}

		liveIncidents := EvaluateToolPolicy(tool, eval, nil, false, 0, map[string]any{"channel": "#incidents"}, nil, nil)
		liveGeneral := EvaluateToolPolicy(tool, eval, nil, false, 0, map[string]any{"channel": "#general"}, nil, nil)
		liveMissing := EvaluateToolPolicy(tool, eval, nil, false, 0, map[string]any{}, nil, nil)

		if liveIncidents.Decision != "ALLOWED" {
			t.Fatalf("expected #incidents allowed, got %+v", liveIncidents)
		}
		if liveGeneral.Decision != "BLOCKED_REMOTE_CONFIG" || liveGeneral.Flag != policyFlag ||
			liveGeneral.BlockResponse["failed_arg_field"] != "channel" || liveGeneral.BlockResponse["fallback_message"] != "Post only to #ops or #incidents." {
			t.Fatalf("expected #general blocked on channel, got %+v", liveGeneral)
		}
		if liveMissing.Decision != "BLOCKED_REMOTE_CONFIG" || liveMissing.Flag != policyFlag ||
			liveMissing.BlockResponse["failed_arg_field"] != "channel" {
			t.Fatalf("expected missing channel blocked on allowlist, got %+v", liveMissing)
		}

		// Offline Simulate using the same policy via EnvironmentDocument.
		raw := withExtraFeatures(t, readFixture(t), "tool_"+tool, policyFlag)
		runs := []db.RunWithCalls{{
			AgentRun: db.AgentRun{RunID: "arg-allow", AgentID: "sre-bot", Env: "prod", Tier: "standard"},
			Calls: []db.ToolCall{
				{ID: 1, StepIndex: 1, ToolName: tool, ArgumentsJSON: json.RawMessage(`{"channel":"#incidents"}`), DependencyKind: "independent"},
				{ID: 2, StepIndex: 2, ToolName: tool, ArgumentsJSON: json.RawMessage(`{"channel":"#general"}`), DependencyKind: "independent"},
				{ID: 3, StepIndex: 3, ToolName: tool, ArgumentsJSON: json.RawMessage(`{}`), DependencyKind: "independent"},
			},
		}}
		ops := []PolicyOp{{Type: SetEnvironmentDefault, FeatureName: policyFlag, Enabled: true, RemoteConfig: policyRaw}}
		report, err := Simulate(t.Context(), raw, runs, ops)
		requireOK(t, err)
		want := []string{liveIncidents.Decision, liveGeneral.Decision, liveMissing.Decision}
		for i, decision := range want {
			if report.Items[i].PolicyDecision != decision {
				t.Fatalf("item %d decision = %s, want %s (%+v)", i, report.Items[i].PolicyDecision, decision, report.Items[i])
			}
		}
	})

	t.Run("string denylist live and offline simulate match", func(t *testing.T) {
		const tool = "purge_cache"
		const policyFlag = "policy_" + tool
		policyRaw := json.RawMessage(`{"arg_rules":[{"field":"cluster","blocked_values":["payments-primary"]}],"fallback_message":"Cannot purge payments-primary."}`)
		eval := &EvalResult{Flags: map[string]FlagEval{
			"tool_" + tool: {Enabled: true},
			policyFlag:     {Enabled: true, StringValue: string(policyRaw)},
		}}

		liveBlocked := EvaluateToolPolicy(tool, eval, nil, false, 0, map[string]any{"cluster": "payments-primary"}, nil, nil)
		liveAllowed := EvaluateToolPolicy(tool, eval, nil, false, 0, map[string]any{"cluster": "search-cache"}, nil, nil)
		liveMissing := EvaluateToolPolicy(tool, eval, nil, false, 0, map[string]any{}, nil, nil)

		if liveBlocked.Decision != "BLOCKED_REMOTE_CONFIG" || liveBlocked.BlockResponse["failed_arg_field"] != "cluster" ||
			liveBlocked.BlockResponse["blocked_value"] != "payments-primary" {
			t.Fatalf("expected payments-primary blocked, got %+v", liveBlocked)
		}
		if liveAllowed.Decision != "ALLOWED" || liveMissing.Decision != "ALLOWED" {
			t.Fatalf("expected search-cache and missing cluster allowed, got %+v / %+v", liveAllowed, liveMissing)
		}

		raw := withExtraFeatures(t, readFixture(t), "tool_"+tool, policyFlag)
		runs := []db.RunWithCalls{{
			AgentRun: db.AgentRun{RunID: "arg-deny", AgentID: "sre-bot", Env: "prod", Tier: "standard"},
			Calls: []db.ToolCall{
				{ID: 1, StepIndex: 1, ToolName: tool, ArgumentsJSON: json.RawMessage(`{"cluster":"payments-primary"}`), DependencyKind: "independent"},
				{ID: 2, StepIndex: 2, ToolName: tool, ArgumentsJSON: json.RawMessage(`{"cluster":"search-cache"}`), DependencyKind: "independent"},
				{ID: 3, StepIndex: 3, ToolName: tool, ArgumentsJSON: json.RawMessage(`{}`), DependencyKind: "independent"},
			},
		}}
		ops := []PolicyOp{{Type: SetEnvironmentDefault, FeatureName: policyFlag, Enabled: true, RemoteConfig: policyRaw}}
		report, err := Simulate(t.Context(), raw, runs, ops)
		requireOK(t, err)
		want := []string{liveBlocked.Decision, liveAllowed.Decision, liveMissing.Decision}
		for i, decision := range want {
			if report.Items[i].PolicyDecision != decision {
				t.Fatalf("item %d decision = %s, want %s (%+v)", i, report.Items[i].PolicyDecision, decision, report.Items[i])
			}
		}
	})

	t.Run("typed scalar strictness for bool and number", func(t *testing.T) {
		const tool = "scale_service"
		const policyFlag = "policy_" + tool
		policyRaw := json.RawMessage(`{"arg_rules":[{"field":"dry_run","allowed_values":[true]},{"field":"replicas","allowed_values":[42,0.5]}],"fallback_message":"Strict scalar check failed."}`)
		eval := &EvalResult{Flags: map[string]FlagEval{
			policyFlag: {Enabled: true, StringValue: string(policyRaw)},
		}}

		// Exact bool true + int/float64 number 42 or 0.5 pass.
		if got := EvaluateToolPolicy(tool, eval, nil, false, 0, map[string]any{"dry_run": true, "replicas": float64(42)}, nil, nil); got.Decision != "ALLOWED" {
			t.Fatalf("expected bool true and float64(42) to match, got %+v", got)
		}
		if got := EvaluateToolPolicy(tool, eval, nil, false, 0, map[string]any{"dry_run": true, "replicas": int(42)}, nil, nil); got.Decision != "ALLOWED" {
			t.Fatalf("expected bool true and int(42) to match, got %+v", got)
		}
		if got := EvaluateToolPolicy(tool, eval, nil, false, 0, map[string]any{"dry_run": true, "replicas": float64(0.5)}, nil, nil); got.Decision != "ALLOWED" {
			t.Fatalf("expected float64(0.5) to match json.Number(0.5), got %+v", got)
		}
		// String "true" must NOT match bool true.
		if got := EvaluateToolPolicy(tool, eval, nil, false, 0, map[string]any{"dry_run": "true", "replicas": 42}, nil, nil); got.Decision != "BLOCKED_REMOTE_CONFIG" || got.BlockResponse["failed_arg_field"] != "dry_run" {
			t.Fatalf("expected string 'true' not to match bool true, got %+v", got)
		}
		// String "42" must NOT match number 42.
		if got := EvaluateToolPolicy(tool, eval, nil, false, 0, map[string]any{"dry_run": true, "replicas": "42"}, nil, nil); got.Decision != "BLOCKED_REMOTE_CONFIG" || got.BlockResponse["failed_arg_field"] != "replicas" {
			t.Fatalf("expected string '42' not to match number 42, got %+v", got)
		}
	})

	t.Run("exact precision for integers above 2^53 in Simulate and EvaluateToolPolicy", func(t *testing.T) {
		const tool = "approve_ledger"
		const policyFlag = "policy_" + tool
		policyRaw := json.RawMessage(`{"arg_rules":[{"field":"account_id","allowed_values":[9007199254740992]}],"fallback_message":"Exact account_id mismatch."}`)
		raw := withExtraFeatures(t, readFixture(t), "tool_"+tool, policyFlag)
		runs := []db.RunWithCalls{{
			AgentRun: db.AgentRun{RunID: "big-int-run", AgentID: "ops-bot", Env: "prod", Tier: "standard"},
			Calls: []db.ToolCall{
				{ID: 1, StepIndex: 1, ToolName: tool, ArgumentsJSON: json.RawMessage(`{"account_id":9007199254740992}`), DependencyKind: "independent"},
				{ID: 2, StepIndex: 2, ToolName: tool, ArgumentsJSON: json.RawMessage(`{"account_id":9007199254740993}`), DependencyKind: "independent"},
			},
		}}
		ops := []PolicyOp{{Type: SetEnvironmentDefault, FeatureName: policyFlag, Enabled: true, RemoteConfig: policyRaw}}
		report, err := Simulate(t.Context(), raw, runs, ops)
		requireOK(t, err)
		if report.Items[0].PolicyDecision != "ALLOWED" {
			t.Fatalf("expected exact 2^53 integer 9007199254740992 to be ALLOWED, got %+v", report.Items[0])
		}
		if report.Items[1].PolicyDecision != "BLOCKED_REMOTE_CONFIG" {
			t.Fatalf("expected 9007199254740993 (2^53+1) to be BLOCKED_REMOTE_CONFIG without float64 rounding collision, got %+v", report.Items[1])
		}
	})
}

func withExtraFeatures(t *testing.T, raw []byte, names ...string) []byte {
	t.Helper()
	var docMap map[string]any
	requireOK(t, json.Unmarshal(raw, &docMap))
	states, _ := docMap["feature_states"].([]any)
	for i, name := range names {
		states = append(states, map[string]any{
			"feature":             map[string]any{"id": 950 + i, "name": name, "type": "STANDARD"},
			"enabled":             true,
			"feature_state_value": nil,
		})
	}
	docMap["feature_states"] = states
	out, err := json.Marshal(docMap)
	requireOK(t, err)
	return out
}

func TestReplayDecisionReason(t *testing.T) {
	for _, tc := range []struct {
		name string
		body map[string]any
		want string
	}{
		{"environment", map[string]any{"blocked_env": "prod"}, "blocked_envs"},
		{"allowlist", map[string]any{"failed_arg_field": "channel"}, "allowed_values"},
		{"blocklist", map[string]any{"failed_arg_field": "channel", "blocked_value": false}, "blocked_values"},
		{"amount", map[string]any{"max_amount": 50, "requested_amount": 100}, "max_amount"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := replayDecisionReason(ToolDecision{Reason: "Escalate to on-call.", BlockResponse: tc.body})
			if !strings.Contains(got, tc.want) || !strings.Contains(got, "Escalate to on-call.") {
				t.Fatalf("missing rule context or fallback in %q", got)
			}
		})
	}
	if got := replayDecisionReason(ToolDecision{Decision: "ALLOWED"}); got != "" {
		t.Fatalf("allowed call received a block reason: %q", got)
	}
}
