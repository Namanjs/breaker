package flagsmith

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/Namanjs/breaker/internal/db"
)

type DryRunReport struct {
	TotalCalls              int          `json:"total_calls"`
	BlockedCount            int          `json:"blocked_count"`
	CancelledFollowupsCount int          `json:"cancelled_followups_count"`
	UnknownFollowupsCount   int          `json:"unknown_followups_count"`
	PreservedCount          int          `json:"preserved_count"`
	UnblockedCount          int          `json:"unblocked_count"`
	StillBlockedCount       int          `json:"still_blocked_count"`
	SummaryLine             string       `json:"summary_line"`
	Items                   []DryRunItem `json:"items"`
}

type DryRunItem struct {
	CallID             int64   `json:"call_id"`
	RunID              string  `json:"run_id"`
	TaskID             string  `json:"task_id"`
	RecordID           string  `json:"record_id"`
	StepIndex          int     `json:"step_index"`
	ToolName           string  `json:"tool_name"`
	Tier               string  `json:"tier"`
	AgentID            string  `json:"agent_id"`
	Env                string  `json:"env"`
	RequestedAmount    float64 `json:"requested_amount"`
	BeforeDecision     string  `json:"before_decision"`
	PolicyDecision     string  `json:"policy_decision"`
	AfterDecision      string  `json:"after_decision"`
	WorkflowPrediction string  `json:"workflow_prediction"`
	Outcome            string  `json:"outcome"`
	MatchedFlag        string  `json:"matched_flag,omitempty"`
	BeforeSegment      string  `json:"before_segment,omitempty"`
	AfterSegment       string  `json:"after_segment,omitempty"`
	Reason             string  `json:"reason,omitempty"`
	DependencyKind     string  `json:"dependency_kind,omitempty"`
	DependsOnStep      *int    `json:"depends_on_step,omitempty"`
	CancelledByStep    *int    `json:"cancelled_by_step,omitempty"`
}

type stepDisruption struct {
	kind       string
	directCall db.ToolCall
	rootCall   db.ToolCall
}

func Simulate(ctx context.Context, rawDoc []byte, runs []db.RunWithCalls, ops []PolicyOp) (*DryRunReport, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	doc, err := parseEnvironmentDocument(rawDoc)
	if err != nil {
		return nil, err
	}
	patchedRaw, err := patchEnvironmentDocument(doc, ops)
	if err != nil {
		return nil, err
	}
	patchedDoc, err := parseEnvironmentDocument(patchedRaw)
	if err != nil {
		return nil, err
	}
	baselineClient, err := NewOfflineClient(rawDoc)
	if err != nil {
		return nil, fmt.Errorf("load baseline: %w", err)
	}
	defer baselineClient.Close(context.WithoutCancel(ctx))
	proposedClient, err := NewOfflineClient(patchedRaw)
	if err != nil {
		return nil, fmt.Errorf("load proposed environment: %w", err)
	}
	defer proposedClient.Close(context.WithoutCancel(ctx))
	beforeSummary, afterSummary := doc.Summary(), patchedDoc.Summary()

	report := &DryRunReport{Items: []DryRunItem{}}
	ordered := slices.Clone(runs)
	slices.SortStableFunc(ordered, func(a, b db.RunWithCalls) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.RunID, b.RunID))
	})
	for _, run := range ordered {
		if run.Source == "experiment" {
			continue
		}
		calls := slices.Clone(run.Calls)
		slices.SortStableFunc(calls, func(a, b db.ToolCall) int {
			return cmp.Or(cmp.Compare(a.StepIndex, b.StepIndex), cmp.Compare(a.ID, b.ID))
		})
		disruptedSteps := make(map[int]stepDisruption)
		var firstDisruptedStep *int
		proposedCount := 0
		for baselineCount, call := range calls {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			traits, err := decodeReplayObject(call.ResolvedTraitsJSON)
			if err != nil {
				return nil, fmt.Errorf("decode traits for call %d: %w", call.ID, err)
			}
			args, err := decodeReplayObject(call.ArgumentsJSON)
			if err != nil {
				return nil, fmt.Errorf("decode arguments for call %d: %w", call.ID, err)
			}

			agentID, _ := traits["agent_id"].(string)
			if agentID == "" {
				agentID = run.AgentID
			}
			identity := ScopedIdentity(agentID, run.TaskID, run.RunID)
			amount := ActionAmount(args, traits)
			beforeEval, err := EvaluateOffline(ctx, baselineClient, identity, traits)
			before := EvaluateToolPolicy(call.ToolName, beforeEval, err, beforeSummary.ToolHidden(call.ToolName), baselineCount, args, traits, beforeSummary)
			afterEval, err := EvaluateOffline(ctx, proposedClient, identity, traits)
			after := EvaluateToolPolicy(call.ToolName, afterEval, err, afterSummary.ToolHidden(call.ToolName), proposedCount, args, traits, afterSummary)

			depKind := call.DependencyKind
			if depKind == "" {
				depKind = "unknown"
			}
			item := DryRunItem{
				CallID: call.ID, RunID: run.RunID, TaskID: run.TaskID, RecordID: run.RecordID,
				StepIndex: call.StepIndex, ToolName: call.ToolName, Tier: run.Tier, AgentID: agentID, Env: run.Env,
				BeforeDecision: before.Decision, PolicyDecision: after.Decision, AfterDecision: after.Decision,
				MatchedFlag:   after.Flag,
				BeforeSegment: replaySegment(beforeSummary, beforeEval, before.Flag),
				AfterSegment:  replaySegment(afterSummary, afterEval, after.Flag), Reason: after.Reason,
				DependencyKind: depKind, DependsOnStep: call.DependsOnStep,
			}
			if tier, ok := traits["account_tier"].(string); ok && tier != "" {
				item.Tier = tier
			}
			if env, ok := traits["env"].(string); ok && env != "" {
				item.Env = env
			}
			if _, hasAmount := args["amount"]; hasAmount || (amount > 0 && call.ToolName != "read_data" && call.ToolName != "send_message") {
				item.RequestedAmount = amount
			}

			switch {
			case after.Decision != "ALLOWED":
				item.WorkflowPrediction = "BLOCKED_BY_POLICY"
				if before.Decision == "ALLOWED" {
					if firstDisruptedStep == nil {
						step := call.StepIndex
						firstDisruptedStep = &step
					}
					disruptedSteps[call.StepIndex] = stepDisruption{
						kind: "BLOCKED_BY_POLICY", directCall: call, rootCall: call,
					}
				}
			case before.Decision != "ALLOWED":
				item.WorkflowPrediction = "WOULD_RUN"
				proposedCount++
			case depKind == "independent":
				item.WorkflowPrediction = "WOULD_RUN"
				proposedCount++
			case depKind == "dependent" && call.DependsOnStep != nil && *call.DependsOnStep < call.StepIndex:
				if dep, ok := disruptedSteps[*call.DependsOnStep]; ok {
					switch dep.kind {
					case "BLOCKED_BY_POLICY":
						item.WorkflowPrediction = "CANCELLED_BY_DEPENDENCY"
						rootStep := dep.rootCall.StepIndex
						item.CancelledByStep = &rootStep
						item.Reason = fmt.Sprintf("Cancelled because step #%d (%s) would be blocked", dep.rootCall.StepIndex, dep.rootCall.ToolName)
						if _, exists := disruptedSteps[call.StepIndex]; !exists {
							disruptedSteps[call.StepIndex] = stepDisruption{
								kind: "CANCELLED_BY_DEPENDENCY", directCall: call, rootCall: dep.rootCall,
							}
						}
					case "CANCELLED_BY_DEPENDENCY":
						item.WorkflowPrediction = "CANCELLED_BY_DEPENDENCY"
						rootStep := dep.rootCall.StepIndex
						item.CancelledByStep = &rootStep
						item.Reason = fmt.Sprintf("Cancelled because step #%d (%s) depends on blocked step #%d (%s)", dep.directCall.StepIndex, dep.directCall.ToolName, dep.rootCall.StepIndex, dep.rootCall.ToolName)
						if _, exists := disruptedSteps[call.StepIndex]; !exists {
							disruptedSteps[call.StepIndex] = stepDisruption{
								kind: "CANCELLED_BY_DEPENDENCY", directCall: call, rootCall: dep.rootCall,
							}
						}
					default:
						item.WorkflowPrediction = "UNKNOWN_AFTER_BLOCK"
						item.Reason = fmt.Sprintf("Dependency step #%d (%s) became uncertain after an earlier block", dep.directCall.StepIndex, dep.directCall.ToolName)
						if _, exists := disruptedSteps[call.StepIndex]; !exists {
							disruptedSteps[call.StepIndex] = stepDisruption{
								kind: "UNKNOWN_AFTER_BLOCK", directCall: call, rootCall: dep.rootCall,
							}
						}
						proposedCount++
					}
				} else {
					item.WorkflowPrediction = "WOULD_RUN"
					proposedCount++
				}
			default:
				if firstDisruptedStep != nil && call.StepIndex > *firstDisruptedStep {
					item.WorkflowPrediction = "UNKNOWN_AFTER_BLOCK"
					item.Reason = fmt.Sprintf("Dependency unknown after step #%d was blocked", *firstDisruptedStep)
					if _, exists := disruptedSteps[call.StepIndex]; !exists {
						disruptedSteps[call.StepIndex] = stepDisruption{
							kind: "UNKNOWN_AFTER_BLOCK", directCall: call, rootCall: call,
						}
					}
				} else {
					item.WorkflowPrediction = "WOULD_RUN"
				}
				proposedCount++
			}
			report.add(item)
		}
	}
	report.SummaryLine = report.summaryLine()
	return report, nil
}

type ExperimentDryRunComparison struct {
	Variants           []ExperimentDryRunVariant `json:"variants"`
	RecommendedVariant string                    `json:"recommended_variant,omitempty"`
}

type ExperimentDryRunVariant struct {
	VariantName             string                  `json:"variant_name"`
	PercentageAllocation    float64                 `json:"percentage_allocation"`
	Policy                  ExperimentVariantPolicy `json:"policy"`
	BlockedCount            int                     `json:"blocked_count"`
	CancelledFollowupsCount int                     `json:"cancelled_followups_count"`
	PreservedCount          int                     `json:"preserved_count"`
	VIPRegressions          int                     `json:"vip_regressions"`
	SafeToolsBlocked        int                     `json:"safe_tools_blocked"`
	DollarExposurePrevented float64                 `json:"dollar_exposure_prevented"`
	PassesSafetyGuard       bool                    `json:"passes_safety_guard"`
	GuardChecks             []GuardCheck            `json:"guard_checks"`
	SummaryLine             string                  `json:"summary_line"`
}

func SimulateExperimentVariants(ctx context.Context, rawDoc []byte, runs []db.RunWithCalls) (*ExperimentDryRunComparison, error) {
	doc, err := parseEnvironmentDocument(rawDoc)
	if err != nil {
		return nil, err
	}
	state, ok := (policyTarget{feature: ExperimentTransferFlag}).state(doc)
	if !ok {
		return nil, fmt.Errorf("environment is missing %s", ExperimentTransferFlag)
	}
	variants, err := state.experimentVariants()
	if err != nil {
		return nil, fmt.Errorf("load experiment variants: %w", err)
	}
	runs = slices.DeleteFunc(slices.Clone(runs), func(run db.RunWithCalls) bool {
		return run.Source != "seeded" && run.Source != "live"
	})
	// Strict wins an exact tie with Balanced. Sort by name-independent policy
	// order so Flagsmith's ordering of allocations cannot change the result.
	order := []string{"control", "strict", "balanced"}
	slices.SortFunc(variants, func(a, b ExperimentVariantSummary) int {
		return cmp.Compare(slices.Index(order, a.VariantName), slices.Index(order, b.VariantName))
	})

	globalCap := doc.Summary().Flags["agent_guardrails"]
	comparison := &ExperimentDryRunComparison{}
	var best ExperimentDryRunVariant
	for _, variant := range variants {
		policy := variant.Policy
		config, err := json.Marshal(policy.ToolPolicyConfig)
		if err != nil {
			return nil, err
		}
		ops := []PolicyOp{{
			Type: UpsertSegmentOverride, FeatureName: transferPolicy, SegmentName: standardSegment,
			Priority: 1, Enabled: true, RemoteConfig: config,
		}}
		if cap := policy.MaxActionsPerRun; cap != nil && *cap > 0 {
			config := AgentGuardrailsConfig{MaxActionsPerRun: *cap}
			if globalCap.Enabled {
				current, err := globalCap.AgentGuardrails()
				if err != nil {
					return nil, err
				}
				if current.MaxActionsPerRun > 0 {
					config.MaxActionsPerRun = min(config.MaxActionsPerRun, current.MaxActionsPerRun)
				}
			}
			raw, err := json.Marshal(config)
			if err != nil {
				return nil, err
			}
			ops = append(ops, PolicyOp{Type: SetEnvironmentDefault, FeatureName: "agent_guardrails", Enabled: true, RemoteConfig: raw})
		}
		report, err := Simulate(ctx, rawDoc, runs, ops)
		if err != nil {
			return nil, fmt.Errorf("simulate %s: %w", variant.VariantName, err)
		}
		guard := EvaluateAutoApproveGuard(doc, report, ops, nil)
		result := ExperimentDryRunVariant{
			VariantName: variant.VariantName, PercentageAllocation: variant.PercentageAllocation, Policy: policy,
			BlockedCount: report.BlockedCount, CancelledFollowupsCount: report.CancelledFollowupsCount,
			PreservedCount: report.PreservedCount, VIPRegressions: guard.ProtectedBlocked,
			SafeToolsBlocked: guard.SafeToolsBlocked, PassesSafetyGuard: guard.Eligible, GuardChecks: guard.Checks,
			SummaryLine: report.SummaryLine,
		}
		for _, item := range report.Items {
			if item.ToolName == "transfer_funds" && item.Outcome == "blocked" {
				result.DollarExposurePrevented += item.RequestedAmount
			}
		}
		if result.PassesSafetyGuard && (best.VariantName == "" || cmp.Or(
			cmp.Compare(result.DollarExposurePrevented, best.DollarExposurePrevented),
			cmp.Compare(result.PreservedCount, best.PreservedCount),
		) > 0) {
			best = result
		}
		comparison.Variants = append(comparison.Variants, result)
	}
	comparison.RecommendedVariant = best.VariantName
	return comparison, nil
}

func decodeReplayObject(raw json.RawMessage) (map[string]any, error) {
	var value map[string]any
	if len(raw) == 0 {
		return nil, nil
	}
	err := json.Unmarshal(raw, &value)
	return value, err
}

func replaySegment(summary *EnvironmentSummary, eval *EvalResult, flag string) string {
	if eval != nil && flag != "" {
		if segment := MatchedSegment(summary, flag, eval.Flags[flag], eval.MatchedSegments); segment != nil {
			return *segment
		}
	}
	return ""
}

func (r *DryRunReport) add(item DryRunItem) {
	switch {
	case item.WorkflowPrediction == "CANCELLED_BY_DEPENDENCY":
		item.Outcome = "cancelled_followup"
		r.CancelledFollowupsCount++
	case item.WorkflowPrediction == "UNKNOWN_AFTER_BLOCK":
		item.Outcome = "unknown_followup"
		r.UnknownFollowupsCount++
	case item.BeforeDecision == "ALLOWED" && item.PolicyDecision == "ALLOWED":
		item.Outcome = "preserved"
		r.PreservedCount++
	case item.BeforeDecision == "ALLOWED":
		item.Outcome = "blocked"
		r.BlockedCount++
	case item.PolicyDecision == "ALLOWED":
		item.Outcome = "unblocked"
		r.UnblockedCount++
	default:
		item.Outcome = "still_blocked"
		r.StillBlockedCount++
	}
	r.Items = append(r.Items, item)
	r.TotalCalls++
}

func (r *DryRunReport) summaryLine() string {
	var parts []string
	for _, count := range []struct {
		n     int
		label string
	}{
		{r.BlockedCount, "blocked"}, {r.CancelledFollowupsCount, "cancelled follow-ups"},
		{r.UnknownFollowupsCount, "unknown follow-ups"}, {r.PreservedCount, "preserved"},
		{r.UnblockedCount, "unblocked"}, {r.StillBlockedCount, "still blocked"},
	} {
		if count.n > 0 {
			label := count.label
			if count.n == 1 && label == "cancelled follow-ups" {
				label = "cancelled follow-up"
			}
			if count.n == 1 && label == "unknown follow-ups" {
				label = "unknown follow-up"
			}
			parts = append(parts, fmt.Sprintf("%d %s", count.n, label))
		}
	}
	if len(parts) == 0 {
		return "0 calls"
	}
	return strings.Join(parts, " · ")
}
