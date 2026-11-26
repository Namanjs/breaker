package experiments

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
	"github.com/Namanjs/breaker/internal/seed"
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
		run("experiment", "completed", "vip", transfer("balanced", allowed, `{"amount":180}`), call("send_message", allowed)),
		run("experiment", "escalated", "standard", call("read_data", blocked), transfer("balanced", blocked, `{"amount":400}`), call("send_message", allowed)),
		run("experiment", "escalated", "standard", transfer("strict", blocked, `{"amount":90}`), call("send_message", allowed)),
		run("experiment", "escalated", "vip", transfer("strict", blocked, `{"amount":200}`), call("send_message", blocked)),
		run("experiment", "completed", "standard", transfer("strict", allowed, `{"amount":35}`)),
		run("experiment", "completed", "standard", transfer("strict", allowed, `{"amount":25}`)),
	})
	want := []VariantMetrics{
		{VariantName: "control", ConfiguredSplitPct: 34},
		{
			VariantName: "strict", ConfiguredSplitPct: 33, ActualSplitPct: 57.1, Runs: 4, Calls: 6, TransferCalls: 4,
			AllowedCount: 3, BlockedCount: 3, EscalatedCount: 2, AllowedRate: 50, BlockedRate: 50, EscalatedRate: 50, CompletedTasks: 2,
			TaskCompletionRate: 50, DollarsAllowed: 60, DollarsBlocked: 290, FalsePositives: 2, RoutineBlocked: 1,
		},
		{
			VariantName: "balanced", ConfiguredSplitPct: 33, ActualSplitPct: 42.9, Runs: 3, Calls: 7, TransferCalls: 3,
			Policy: summary.ExperimentVariants[0].Policy, AllowedCount: 5, BlockedCount: 2, EscalatedCount: 1, AllowedRate: 71.4,
			BlockedRate: 28.6, EscalatedRate: 33.3, CompletedTasks: 2, TaskCompletionRate: 66.7, DollarsAllowed: 270,
			DollarsBlocked: 400, VIPProtected: 1, FalsePositives: 1,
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
	balanced := VariantMetrics{VariantName: "balanced", Runs: 10, TaskCompletionRate: 70, DollarsBlocked: 1600}
	vipRegression := balanced
	vipRegression.FalsePositives = 1
	exactTie := strict
	exactTie.VariantName = "balanced"
	dollarTieBreak := exactTie
	dollarTieBreak.DollarsBlocked++
	routineTieBreak := exactTie
	routineTieBreak.DollarsBlocked--
	strict.RoutineBlocked = 1
	exactTie.RoutineBlocked = 1
	dollarTieBreak.RoutineBlocked = 1
	atFloor := balanced
	atFloor.TaskCompletionRate = 50
	for _, tc := range []struct {
		name, want, contains string
		live                 []VariantMetrics
	}{
		{"offline", "strict", "Offline Dry Run", nil},
		{"balanced beats strict", "balanced", "$1,600", []VariantMetrics{control, balanced, strict}},
		{"50 percent floor", "balanced", "highest qualifying task completion rate", []VariantMetrics{strict, atFloor}},
		{"fallback below floor", "strict", "fallback below the 50% task completion floor", []VariantMetrics{control, strict}},
		{"false positives disqualify", "strict", "$980", []VariantMetrics{control, vipRegression, strict}},
		{"routine blocks break tie before dollars", "balanced", "", []VariantMetrics{routineTieBreak, strict}},
		{"dollars break tie", "balanced", "", []VariantMetrics{dollarTieBreak, strict}},
		{"balanced wins exact tie", "balanced", "", []VariantMetrics{exactTie, strict}},
		{"no safe live variant", "", "No live variant", []VariantMetrics{control, vipRegression}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			winner, reason := RecommendWinner(tc.live, offline)
			if winner != tc.want || reason == "" || (tc.contains != "" && !strings.Contains(reason, tc.contains)) {
				t.Fatalf("got %q (%s), want %q containing %q", winner, reason, tc.want, tc.contains)
			}
		})
	}
}

func TestSyntheticCohortOfflineSplit(t *testing.T) {
	raw, err := os.ReadFile("../flagsmith/testdata/environment.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc flagsmith.EnvironmentDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	summary := doc.Summary()
	client, err := flagsmith.NewOfflineClient(raw)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close(t.Context())

	var assignments [2][seed.ExperimentRecordCount]string
	for pass := range assignments {
		amounts := make(map[string]map[float64]int)
		var runs []db.RunWithCalls
		for i := range seed.ExperimentRecordCount {
			record := seed.ExperimentRecord(i)
			identifier := flagsmith.ExperimentIdentity(record.RecordID)
			traits := map[string]any{
				"account_tier": record.Tier, "env": record.Env, "resource_kind": record.Kind, "agent_id": "finance-bot", "amount": record.Amount,
				flagsmith.ExperimentCohortTrait: flagsmith.ExperimentTransferCohort,
			}
			eval, err := flagsmith.EvaluateOffline(t.Context(), client, identifier, traits)
			if err != nil {
				t.Fatal(err)
			}
			flag := eval.Flags[flagsmith.ExperimentTransferFlag]
			variant, err := flag.ExperimentPolicy()
			if err != nil {
				t.Fatal(err)
			}
			args := map[string]any{"amount": record.Amount}
			decision := flagsmith.EvaluateToolPolicy("transfer_funds", eval, nil, false, 1, args, traits, summary)
			if decision.ExperimentVariant != variant.VariantName {
				t.Fatalf("%s: assigned %s, recorded %q", identifier, variant.VariantName, decision.ExperimentVariant)
			}
			assignments[pass][i] = decision.ExperimentVariant
			status := "completed"
			if decision.Decision != "ALLOWED" {
				status = "escalated"
			}
			if record.Tier == "vip" {
				segment := flagsmith.MatchedSegment(summary, decision.Flag, eval.Flags[decision.Flag], eval.MatchedSegments)
				if decision.Decision != "ALLOWED" || decision.Flag != "policy_transfer_funds" || segment == nil || *segment != "vip_accounts" {
					t.Fatalf("%s: VIP transfer did not use its protected override: %+v", identifier, decision)
				}
			} else {
				if amounts[variant.VariantName] == nil {
					amounts[variant.VariantName] = make(map[float64]int)
				}
				amounts[variant.VariantName][record.Amount]++
			}

			rawArgs, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			runs = append(runs, db.RunWithCalls{
				AgentRun: db.AgentRun{Source: "experiment", Tier: record.Tier, Status: status},
				Calls: []db.ToolCall{{
					ToolName: "transfer_funds", ExperimentVariant: &decision.ExperimentVariant, Decision: decision.Decision, ArgumentsJSON: rawArgs,
				}},
			})
		}

		metrics := ComputeMetrics(summary, runs)
		vipProtected := 0
		for _, variant := range metrics {
			if variant.Runs < 8 || variant.FalsePositives != 0 || variant.VIPProtected == 0 {
				t.Fatalf("unexpected variant coverage: %+v", variant)
			}
			vipProtected += variant.VIPProtected
			for _, amount := range []float64{400, 90, 35} {
				if amounts[variant.VariantName][amount] == 0 {
					t.Fatalf("%s has no $%g standard transfers", variant.VariantName, amount)
				}
			}
		}
		if len(metrics) != 3 || vipProtected != 6 {
			t.Fatalf("expected three variants protecting six VIP transfers, got %+v", metrics)
		}
		if winner, reason := RecommendWinner(metrics, nil); winner != "balanced" {
			t.Fatalf("winner is %q: %s", winner, reason)
		}
	}
	if assignments[0] != assignments[1] {
		t.Fatalf("variant assignments changed: %v vs %v", assignments[0], assignments[1])
	}
}
