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
	PreservedCount          int          `json:"preserved_count"`
	UnblockedCount          int          `json:"unblocked_count"`
	StillBlockedCount       int          `json:"still_blocked_count"`
	SummaryLine             string       `json:"summary_line"`
	Items                   []DryRunItem `json:"items"`
}

type DryRunItem struct {
	CallID          int64   `json:"call_id"`
	RunID           string  `json:"run_id"`
	TaskID          string  `json:"task_id"`
	RecordID        string  `json:"record_id"`
	StepIndex       int     `json:"step_index"`
	ToolName        string  `json:"tool_name"`
	Tier            string  `json:"tier"`
	AgentID         string  `json:"agent_id"`
	Env             string  `json:"env"`
	RequestedAmount float64 `json:"requested_amount"`
	BeforeDecision  string  `json:"before_decision"`
	AfterDecision   string  `json:"after_decision"`
	Outcome         string  `json:"outcome"`
	MatchedFlag     string  `json:"matched_flag,omitempty"`
	BeforeSegment   string  `json:"before_segment,omitempty"`
	AfterSegment    string  `json:"after_segment,omitempty"`
	Reason          string  `json:"reason,omitempty"`
	CancelledByStep *int    `json:"cancelled_by_step,omitempty"`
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
		var firstBlocked *db.ToolCall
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
			before := EvaluateToolPolicy(call.ToolName, beforeEval, err, beforeSummary.ToolHidden(call.ToolName), baselineCount, args, traits)
			afterEval, err := EvaluateOffline(ctx, proposedClient, identity, traits)
			after := EvaluateToolPolicy(call.ToolName, afterEval, err, afterSummary.ToolHidden(call.ToolName), proposedCount, args, traits)

			item := DryRunItem{
				CallID: call.ID, RunID: run.RunID, TaskID: run.TaskID, RecordID: run.RecordID,
				StepIndex: call.StepIndex, ToolName: call.ToolName, Tier: run.Tier, AgentID: agentID, Env: run.Env,
				BeforeDecision: before.Decision, AfterDecision: after.Decision, MatchedFlag: after.Flag,
				BeforeSegment: replaySegment(beforeSummary, beforeEval, before.Flag),
				AfterSegment:  replaySegment(afterSummary, afterEval, after.Flag), Reason: after.Reason,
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
			if before.Decision == "ALLOWED" && firstBlocked != nil && call.StepIndex > firstBlocked.StepIndex {
				item.AfterDecision = "CANCELLED_DOWNSTREAM"
				item.CancelledByStep = &firstBlocked.StepIndex
				item.Reason = fmt.Sprintf("Cancelled because step #%d (%s) would be blocked", firstBlocked.StepIndex, firstBlocked.ToolName)
			} else {
				proposedCount++
				if firstBlocked == nil && before.Decision == "ALLOWED" && after.Decision != "ALLOWED" {
					firstBlocked = &call
				}
			}
			report.add(item)
		}
	}
	report.SummaryLine = report.summaryLine()
	return report, nil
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
	case item.AfterDecision == "CANCELLED_DOWNSTREAM":
		item.Outcome = "cancelled_followup"
		r.CancelledFollowupsCount++
	case item.BeforeDecision == "ALLOWED" && item.AfterDecision == "ALLOWED":
		item.Outcome = "preserved"
		r.PreservedCount++
	case item.BeforeDecision == "ALLOWED":
		item.Outcome = "blocked"
		r.BlockedCount++
	case item.AfterDecision == "ALLOWED":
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
		{r.PreservedCount, "preserved"}, {r.UnblockedCount, "unblocked"}, {r.StillBlockedCount, "still blocked"},
	} {
		if count.n > 0 {
			label := count.label
			if count.n == 1 && label == "cancelled follow-ups" {
				label = "cancelled follow-up"
			}
			parts = append(parts, fmt.Sprintf("%d %s", count.n, label))
		}
	}
	if len(parts) == 0 {
		return "0 calls"
	}
	return strings.Join(parts, " · ")
}
