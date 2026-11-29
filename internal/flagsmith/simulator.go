package flagsmith

import (
	"bytes"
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
				AfterSegment:  replaySegment(afterSummary, afterEval, after.Flag), Reason: replayDecisionReason(after),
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

			dep, explicitDependency := stepDisruption{}, depKind == "dependent" &&
				call.DependsOnStep != nil && *call.DependsOnStep < call.StepIndex
			if explicitDependency {
				dep = disruptedSteps[*call.DependsOnStep]
			}
			switch {
			case dep.kind == "BLOCKED_BY_POLICY" || dep.kind == "CANCELLED_BY_DEPENDENCY":
				item.WorkflowPrediction = "CANCELLED_BY_DEPENDENCY"
				rootStep := dep.rootCall.StepIndex
				item.CancelledByStep = &rootStep
				if dep.kind == "BLOCKED_BY_POLICY" {
					item.Reason = fmt.Sprintf("Cancelled because step #%d (%s) would be blocked", rootStep, dep.rootCall.ToolName)
				} else {
					item.Reason = fmt.Sprintf("Cancelled because step #%d (%s) depends on blocked step #%d (%s)", dep.directCall.StepIndex, dep.directCall.ToolName, rootStep, dep.rootCall.ToolName)
				}
				disruptedSteps[call.StepIndex] = stepDisruption{
					kind: "CANCELLED_BY_DEPENDENCY", directCall: call, rootCall: dep.rootCall,
				}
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

			case depKind == "independent":
				item.WorkflowPrediction = "WOULD_RUN"

			case explicitDependency:
				item.WorkflowPrediction = "WOULD_RUN"
				if dep.kind == "UNKNOWN_AFTER_BLOCK" {
					item.WorkflowPrediction = "UNKNOWN_AFTER_BLOCK"
					item.Reason = fmt.Sprintf("Dependency step #%d (%s) became uncertain after an earlier block", dep.directCall.StepIndex, dep.directCall.ToolName)
					disruptedSteps[call.StepIndex] = stepDisruption{
						kind: "UNKNOWN_AFTER_BLOCK", directCall: call, rootCall: dep.rootCall,
					}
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

			}
			// Denied attempts still consume budget. A cancelled follow-up is never attempted.
			if item.WorkflowPrediction != "CANCELLED_BY_DEPENDENCY" {
				proposedCount++
			}
			report.add(item)
		}
	}
	report.SummaryLine = report.summaryLine()
	return report, nil
}

func replayDecisionReason(decision ToolDecision) string {
	var detail string
	switch {
	case decision.BlockResponse["blocked_env"] != nil:
		detail = fmt.Sprintf("Blocked by blocked_envs for environment %q.", decision.BlockResponse["blocked_env"])
	case decision.BlockResponse["blocked_value"] != nil:
		detail = fmt.Sprintf("Argument %q matched a blocked_values rule.", decision.BlockResponse["failed_arg_field"])
	case decision.BlockResponse["failed_arg_field"] != nil:
		detail = fmt.Sprintf("Argument %q did not meet its allowed_values rule.", decision.BlockResponse["failed_arg_field"])
	case decision.BlockResponse["max_amount"] != nil:
		detail = fmt.Sprintf("Requested amount %v exceeds max_amount %v.", decision.BlockResponse["requested_amount"], decision.BlockResponse["max_amount"])
	}
	if detail == "" {
		return decision.Reason
	}
	return strings.TrimSpace(detail + " " + decision.Reason)
}

func decodeReplayObject(raw json.RawMessage) (map[string]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var value map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	err := decoder.Decode(&value)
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
