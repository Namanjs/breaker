package experiments

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
)

func TestComputeMetrics(t *testing.T) {
	summary := &flagsmith.EnvironmentSummary{ExperimentVariants: []flagsmith.ExperimentVariantSummary{
		{VariantName: "balanced", PercentageAllocation: 33, Policy: flagsmith.ExperimentVariantPolicy{VariantName: "balanced"}},
		{VariantName: "control", PercentageAllocation: 34},
		{VariantName: "strict", PercentageAllocation: 33},
	}}
	empty := ComputeMetrics(summary, nil)
	if len(empty) != 3 || empty[0].VariantName != "control" || empty[1].VariantName != "strict" ||
		empty[2].VariantName != "balanced" || empty[2].Runs != 0 || empty[2].ActualSplitPct != 0 {
		t.Fatalf("invalid empty metrics: %+v", empty)
	}
	const allowed = "ALLOWED"
	const blocked = "BLOCKED_REMOTE_CONFIG"
	call := func(tool, decision string) db.ToolCall { return db.ToolCall{ToolName: tool, Decision: decision} }
	transfer := func(variant, decision, args string) db.ToolCall {
		return db.ToolCall{ToolName: "transfer_funds", Decision: decision, ExperimentVariant: &variant, ArgumentsJSON: json.RawMessage(args)}
	}
	run := func(source, status, tier string, calls ...db.ToolCall) db.RunWithCalls {
		return db.RunWithCalls{AgentRun: db.AgentRun{Source: source, Tier: tier, Status: status}, Calls: calls}
	}
	metrics := ComputeMetrics(summary, []db.RunWithCalls{
		run("seeded", "completed", "standard", transfer("control", allowed, `{"amount":400}`)),
		run("experiment", "running", "standard", call("read_data", allowed)),
		run("experiment", "completed", "standard", transfer("balanced", allowed, `{"amount":90}`), call("send_message", allowed)),
		run("experiment", "escalated", "standard", call("read_data", blocked), transfer("balanced", blocked, `{"amount":400}`), call("send_message", allowed)),
		run("experiment", "escalated", "standard", transfer("strict", blocked, `{"amount":90}`), call("send_message", allowed)),
		run("experiment", "escalated", "vip", transfer("strict", blocked, `{"amount":200}`), call("send_message", blocked)),
		run("experiment", "completed", "standard", transfer("strict", allowed, `{"amount":35}`)),
		run("experiment", "completed", "standard", transfer("strict", allowed, `{"amount":25}`)),
	})
	want := []VariantMetrics{
		{VariantName: "control", ConfiguredSplitPct: 34},
		{
			VariantName: "strict", ConfiguredSplitPct: 33, ActualSplitPct: 66.7, Runs: 4, Calls: 6, TransferCalls: 4,
			AllowedCount: 3, BlockedCount: 3, EscalatedCount: 2, AllowedRate: 50, BlockedRate: 50, EscalatedRate: 50, CompletedTasks: 2,
			TaskCompletionRate: 50, DollarsAllowed: 60, DollarsBlocked: 290, FalsePositives: 2, RoutineBlocked: 1,
		},
		{
			VariantName: "balanced", ConfiguredSplitPct: 33, ActualSplitPct: 33.3, Runs: 2, Calls: 5, TransferCalls: 2,
			Policy: summary.ExperimentVariants[0].Policy, AllowedCount: 3, BlockedCount: 2, EscalatedCount: 1, AllowedRate: 60,
			BlockedRate: 40, EscalatedRate: 50, CompletedTasks: 1, TaskCompletionRate: 50, DollarsAllowed: 90,
			DollarsBlocked: 400, FalsePositives: 1,
		},
	}
	// The fixture does not use any pointer or slice fields in the policies.
	for i, m := range metrics {
		actual, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		expected, err := json.Marshal(want[i])
		if err != nil || !slices.Equal(actual, expected) {
			t.Fatalf("got %s, want %s", actual, expected)
		}
	}
}

func TestRecommendWinner(t *testing.T) {
	offline := &flagsmith.ExperimentDryRunComparison{RecommendedVariant: "strict"}
	control := VariantMetrics{VariantName: "control", Runs: 8, TaskCompletionRate: 100}
	strict := VariantMetrics{VariantName: "strict", Runs: 10, TaskCompletionRate: 30, DollarsBlocked: 980}
	balanced := VariantMetrics{VariantName: "balanced", Runs: 10, TaskCompletionRate: 70, DollarsBlocked: 800}
	vipRegression := balanced
	vipRegression.FalsePositives = 1
	exactTie := strict
	exactTie.VariantName = "balanced"
	dollarTieBreak := exactTie
	dollarTieBreak.DollarsBlocked++
	for _, tc := range []struct {
		name, want string
		live       []VariantMetrics
	}{
		{"offline", "strict", nil},
		{"completion wins", "balanced", []VariantMetrics{control, balanced, strict}},
		{"false positives disqualify", "strict", []VariantMetrics{control, vipRegression, strict}},
		{"dollars break tie", "balanced", []VariantMetrics{dollarTieBreak, strict}},
		{"balanced wins exact tie", "balanced", []VariantMetrics{exactTie, strict}},
		{"no safe live variant", "", []VariantMetrics{control, vipRegression}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			winner, reason := RecommendWinner(tc.live, offline)
			if winner != tc.want || reason == "" {
				t.Fatalf("got %q (%s), want %q", winner, reason, tc.want)
			}
		})
	}
}
