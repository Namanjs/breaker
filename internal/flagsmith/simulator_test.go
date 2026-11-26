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
	"sync/atomic"
	"testing"
	"time"

	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/seed"
)

func TestExperimentVariantsAndPrecedence(t *testing.T) {
	raw := readFixture(t)
	patched, err := PatchEnvironmentDocument(raw, []PolicyOp{transferCap(standardSegment, 1, 50)})
	requireOK(t, err)
	doc, err := parseEnvironmentDocument(patched)
	requireOK(t, err)
	summary := doc.Summary()
	client, err := NewOfflineClient(patched)
	requireOK(t, err)
	defer client.Close(t.Context())

	seen := make(map[string]int)
	for i := 1; i <= 36; i++ {
		identity := fmt.Sprintf("exp-id-%02d", i)
		cohort := map[string]any{"account_tier": "standard", ExperimentCohortTrait: ExperimentTransferCohort}
		eval, err := EvaluateOffline(t.Context(), client, identity, cohort)
		requireOK(t, err)
		variant, err := eval.Flags[ExperimentTransferFlag].ExperimentPolicy()
		requireOK(t, err)
		seen[variant.VariantName]++
		args := map[string]any{"amount": 100}
		got := EvaluateToolPolicy("transfer_funds", eval, nil, false, 0, args, cohort, summary)
		if got.ExperimentVariant != variant.VariantName || got.Flag != ExperimentTransferFlag ||
			(got.Decision == "ALLOWED") != (variant.VariantName != "strict") {
			t.Fatalf("cohort %s variant %s got %+v", identity, variant.VariantName, got)
		}

		normal := map[string]any{"account_tier": "standard"}
		normalEval, err := EvaluateOffline(t.Context(), client, identity, normal)
		requireOK(t, err)
		live := EvaluateToolPolicy("transfer_funds", normalEval, nil, false, 0, args, normal, summary)
		if live.Decision != "BLOCKED_REMOTE_CONFIG" || live.Flag != transferPolicy || live.ExperimentVariant != "" ||
			live.BlockResponse["max_amount"] != float64(50) {
			t.Fatalf("non-cohort %s bypassed the $50 override: %+v", identity, live)
		}
	}
	for _, variant := range []string{"control", "strict", "balanced"} {
		if seen[variant] < 6 {
			t.Fatalf("expected at least six identities in each variant, got %v", seen)
		}
	}
	t.Logf("36 offline bucket assignments = %v", seen)

	for _, tc := range []struct {
		name, tier, variant, decision, flag, assignment string
		amount, count, globalCap                        int
		kill, experiment                                bool
	}{
		{name: "kill before VIP and experiment", tier: "vip", variant: experimentStrict, amount: 300, kill: true, experiment: true, decision: "BLOCKED_KILL_SWITCH", flag: transferTool},
		{name: "VIP preserves an eligible transfer", tier: "vip", variant: experimentStrict, amount: 180, experiment: true, decision: "ALLOWED", flag: transferPolicy, assignment: "strict"},
		{name: "VIP still blocks above its cap", tier: "vip", variant: experimentControl, amount: 300, experiment: true, decision: "BLOCKED_REMOTE_CONFIG", flag: transferPolicy, assignment: "control"},
		{name: "disabled experiment uses standard override", tier: "standard", variant: experimentControl, amount: 100, decision: "BLOCKED_REMOTE_CONFIG", flag: transferPolicy},
		{name: "default policy for unmatched identity", amount: 300, decision: "ALLOWED", flag: transferPolicy},
		{name: "balanced enforces its run cap", tier: "standard", variant: experimentBalanced, amount: 35, count: 3, globalCap: 6, experiment: true, decision: "BLOCKED_RATE_LIMIT", flag: ExperimentTransferFlag, assignment: "balanced"},
		{name: "global cap can be stricter", tier: "standard", variant: experimentBalanced, amount: 35, count: 2, globalCap: 2, experiment: true, decision: "BLOCKED_RATE_LIMIT", flag: "agent_guardrails", assignment: "balanced"},
		{name: "variant transfer policy wins before rate limit", tier: "standard", variant: experimentBalanced, amount: 250, count: 6, globalCap: 6, experiment: true, decision: "BLOCKED_REMOTE_CONFIG", flag: ExperimentTransferFlag, assignment: "balanced"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			traits := map[string]any{"account_tier": tc.tier, ExperimentCohortTrait: ExperimentTransferCohort}
			eval, err := EvaluateOffline(t.Context(), client, "precedence-check", traits)
			requireOK(t, err)
			eval.Flags[ExperimentTransferFlag] = flagEval(tc.experiment, tc.variant)
			eval.Flags[transferTool] = flagEval(!tc.kill, nil)
			eval.Flags["agent_guardrails"] = flagEval(true, fmt.Sprintf(`{"max_actions_per_run":%d}`, tc.globalCap))
			got := EvaluateToolPolicy("transfer_funds", eval, nil, false, tc.count, map[string]any{"amount": tc.amount}, traits, summary)
			if got.Decision != tc.decision || got.Flag != tc.flag || got.ExperimentVariant != tc.assignment {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestSimulateExperimentVariants(t *testing.T) {
	runs, err := seed.HistoricalTrace(time.Now())
	requireOK(t, err)
	experimentRun := runs[0]
	experimentRun.Source = "experiment"
	runs = append(runs, experimentRun)
	raw := readFixture(t)
	comparison, err := SimulateExperimentVariants(t.Context(), raw, runs)
	requireOK(t, err)
	if comparison.RecommendedVariant != "strict" || len(comparison.Variants) != 3 {
		t.Fatalf("unexpected comparison: %+v", comparison)
	}
	for _, want := range []struct {
		name                          string
		percentage, exposure          float64
		blocked, cancelled, preserved int
		passes                        bool
		line                          string
	}{
		{"control", 34, 0, 0, 0, 15, false, "15 preserved"},
		{"strict", 33, 675, 2, 2, 11, true, "2 blocked · 2 cancelled follow-ups · 11 preserved"},
		{"balanced", 33, 675, 2, 2, 11, true, "2 blocked · 2 cancelled follow-ups · 11 preserved"},
	} {
		i := slices.IndexFunc(comparison.Variants, func(v ExperimentDryRunVariant) bool { return v.VariantName == want.name })
		got := comparison.Variants[i]
		if got.PercentageAllocation != want.percentage || got.Policy.VariantName != want.name ||
			got.DollarExposurePrevented != want.exposure || got.BlockedCount != want.blocked ||
			got.CancelledFollowupsCount != want.cancelled || got.PreservedCount != want.preserved ||
			got.VIPRegressions != 0 || got.SafeToolsBlocked != 0 || got.PassesSafetyGuard != want.passes ||
			len(got.GuardChecks) != 4 || got.SummaryLine != want.line {
			t.Fatalf("unexpected %s comparison: %+v", want.name, got)
		}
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
			if item.ToolName != "transfer_funds" || item.TaskID != fmt.Sprintf("task-hist-%d", want.ticket) ||
				item.StepIndex != 2 || item.AgentID != "finance-bot" || item.Env != "prod" || item.RequestedAmount != want.amount || item.MatchedFlag != transferPolicy ||
				item.AfterDecision != want.decision || item.BeforeSegment != want.old || item.AfterSegment != want.target {
				t.Fatalf("H%d transfer = %+v", want.ticket, item)
			}
		}
		if item := report.Items[11]; item.AgentID != "infra-bot" || item.Env != "staging" || item.Tier != "standard" {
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
				if item.AfterDecision != "BLOCKED_KILL_SWITCH" || item.MatchedFlag != transferTool || item.AfterSegment != "" {
					t.Fatalf("transfer escaped the global kill switch: %+v", item)
				}
			case item.ToolName == "send_message" && item.StepIndex == 3:
				assertCancelledReply(t, item)
			default:
				if item.AfterDecision != "ALLOWED" {
					t.Fatalf("unrelated call was affected: %+v", item)
				}
			}
		}
	})
}

func TestSimulateRateLimitAndCancellation(t *testing.T) {
	raw := readFixture(t)
	// Step 2 is cancelled under the proposal. The baseline blocked step 3
	// by its count. The proposal counts only calls that were attempted.
	base, err := PatchEnvironmentDocument(raw, []PolicyOp{{Type: SetEnvironmentDefault, FeatureName: "agent_guardrails",
		Enabled: true, RemoteConfig: json.RawMessage(`{"max_actions_per_run":2}`)}})
	requireOK(t, err)
	runs := []db.RunWithCalls{{
		AgentRun: db.AgentRun{RunID: "rate-limit"},
		Calls: []db.ToolCall{
			{ID: 40, StepIndex: 3, ToolName: "read_data"},
			{ID: 30, StepIndex: 2, ToolName: "send_message"},
			{ID: 20, StepIndex: 1, ToolName: "transfer_funds", ArgumentsJSON: json.RawMessage(`{}`),
				ResolvedTraitsJSON: json.RawMessage(`{"account_tier":"standard","amount":400}`)},
			{ID: 10, StepIndex: 1, ToolName: "send_message"},
		},
	}}
	report, err := Simulate(t.Context(), base, runs, []PolicyOp{transferCap(standardSegment, 1, 50)})
	requireOK(t, err)
	// The preceding send_message counts as an action, but is itself exempt
	// from the rate limit. Equal step indexes use the call ID as a tiebreaker.
	want := []string{"ALLOWED", "BLOCKED_REMOTE_CONFIG", "CANCELLED_DOWNSTREAM", "BLOCKED_RATE_LIMIT"}
	for i, item := range report.Items {
		if item.CallID != int64(10*(i+1)) || item.AfterDecision != want[i] {
			t.Fatalf("unexpected replay item %d: %+v", i, item)
		}
	}
	if report.Items[1].RequestedAmount != 400 || report.StillBlockedCount != 1 {
		t.Fatalf("unexpected replay summary: %+v", report)
	}
	// A limit of three lets step 3 through once the cancelled step is
	// excluded from the proposed count.
	report, err = Simulate(t.Context(), base, runs, []PolicyOp{
		transferCap(standardSegment, 1, 50),
		{Type: SetEnvironmentDefault, FeatureName: "agent_guardrails", Enabled: true, RemoteConfig: json.RawMessage(`{"max_actions_per_run":3}`)},
	})
	requireOK(t, err)
	if item := report.Items[3]; item.BeforeDecision != "BLOCKED_RATE_LIMIT" || item.AfterDecision != "ALLOWED" ||
		item.Outcome != "unblocked" || report.UnblockedCount != 1 {
		t.Fatalf("cancelled call consumed the proposed action budget: %+v", item)
	}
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
		{Type: RemoveSegmentOverride, FeatureName: transferPolicy, SegmentName: rolloutSegment},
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
		report.CancelledFollowupsCount != cancelled || report.PreservedCount != preserved ||
		report.UnblockedCount != 0 || report.StillBlockedCount != 0 || report.SummaryLine != summary {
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
	if item.ToolName != "send_message" || item.AfterDecision != "CANCELLED_DOWNSTREAM" || item.Outcome != "cancelled_followup" ||
		item.CancelledByStep == nil || *item.CancelledByStep != 2 || item.Reason != "Cancelled because step #2 (transfer_funds) would be blocked" {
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
