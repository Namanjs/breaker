package flagsmith

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	sdk "github.com/Flagsmith/flagsmith-go-client/v5"
	"github.com/Namanjs/breaker/internal/db"
)

type ObservedCall = db.ObservedCall

type VerificationItem struct {
	CallID           int64  `json:"call_id"`
	RunID            string `json:"run_id"`
	ToolName         string `json:"tool_name"`
	PolicyRevision   string `json:"policy_revision"`
	ExpectedDecision string `json:"expected_decision,omitempty"`
	ExpectedFlag     string `json:"expected_flag,omitempty"`
	ObservedDecision string `json:"observed_decision"`
	ObservedFlag     string `json:"observed_flag,omitempty"`
	UpstreamError    bool   `json:"upstream_error,omitempty"`
	Outcome          string `json:"outcome"`
}

type DeploymentVerification struct {
	DeploymentID            int64              `json:"deployment_id"`
	ReviewID                *int64             `json:"review_id,omitempty"`
	DeploymentStatus        string             `json:"deployment_status"`
	EffectivePolicyRevision string             `json:"effective_policy_revision"`
	Status                  string             `json:"status"`
	Truncated               bool               `json:"truncated"`
	PostDeployCallsObserved int                `json:"post_deploy_calls_observed"`
	MatchingRevisionCalls   int                `json:"matching_revision_calls"`
	UnattributedCalls       int                `json:"unattributed_calls"`
	MatchingAttempts        int                `json:"matching_attempts"`
	BlockedCount            int                `json:"blocked_count"`
	UnexpectedAllows        int                `json:"unexpected_allows"`
	UnexpectedBlocks        int                `json:"unexpected_blocks"`
	MismatchedBlocks        int                `json:"mismatched_blocks"`
	OutOfScopeDiscrepancies int                `json:"out_of_scope_discrepancies"`
	PreservedAllowedCount   int                `json:"preserved_allowed_count"`
	Summary                 string             `json:"summary"`
	Evidence                []VerificationItem `json:"evidence"`
}

// VerifyDeployment deterministically checks observed post-deployment live tool
// calls stamped with deployment.EffectivePolicyRevision against the deployed
// Flagsmith policy document and operations.
func VerifyDeployment(
	ctx context.Context,
	rawDeployedDoc []byte,
	deployment db.PolicyDeployment,
	ops []PolicyOp,
	observed []ObservedCall,
) (*DeploymentVerification, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	v := &DeploymentVerification{
		DeploymentID:            deployment.ID,
		ReviewID:                deployment.ReviewID,
		DeploymentStatus:        deployment.Status,
		EffectivePolicyRevision: deployment.EffectivePolicyRevision,
		PostDeployCallsObserved: len(observed),
		Evidence:                make([]VerificationItem, 0, len(observed)),
	}

	opFeatures := make(map[string]bool, len(ops))
	for _, op := range ops {
		if op.FeatureName != "" {
			opFeatures[op.FeatureName] = true
		}
	}

	var deployedSummary *EnvironmentSummary
	var offlineClient *sdk.Client

	if deployment.EffectivePolicyRevision != "" && len(rawDeployedDoc) > 0 {
		for _, call := range observed {
			if call.PolicyRevision != "" && call.PolicyRevision == deployment.EffectivePolicyRevision {
				deployedDoc, err := parseEnvironmentDocument(rawDeployedDoc)
				if err != nil {
					return nil, err
				}
				deployedSummary = deployedDoc.Summary()
				client, err := NewOfflineClient(rawDeployedDoc)
				if err != nil {
					return nil, fmt.Errorf("load deployed environment: %w", err)
				}
				offlineClient = client
				defer offlineClient.Close(context.WithoutCancel(ctx))
				break
			}
		}
	}

	for _, call := range observed {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		observedFlag := ""
		if call.MatchedFlag != nil {
			observedFlag = *call.MatchedFlag
		}
		item := VerificationItem{
			CallID:           call.ID,
			RunID:            call.RunID,
			ToolName:         call.ToolName,
			PolicyRevision:   call.PolicyRevision,
			ObservedDecision: call.Decision,
			ObservedFlag:     observedFlag,
			UpstreamError:    call.Decision == "ALLOWED" && responseHasUpstreamError(call.ResponseJSON),
		}

		if deployment.EffectivePolicyRevision == "" || offlineClient == nil || call.PolicyRevision == "" || call.PolicyRevision != deployment.EffectivePolicyRevision {
			item.Outcome = "unattributed"
			v.UnattributedCalls++
			v.Evidence = append(v.Evidence, item)
			continue
		}

		v.MatchingRevisionCalls++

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
			agentID = call.AgentID
		}
		identity := ScopedIdentity(agentID, call.TaskID, call.RunID)
		eval, evalErr := EvaluateOffline(ctx, offlineClient, identity, traits)
		stepCount := max(call.StepIndex-1, 0)
		expected := EvaluateToolPolicy(call.ToolName, eval, evalErr, deployedSummary.ToolHidden(call.ToolName), stepCount, args, traits, deployedSummary)
		item.ExpectedDecision = expected.Decision
		item.ExpectedFlag = expected.Flag

		if expected.Decision != "ALLOWED" && (len(opFeatures) == 0 || opFeatures[expected.Flag]) {
			v.MatchingAttempts++
			switch {
			case call.Decision == "ALLOWED":
				v.UnexpectedAllows++
				item.Outcome = "unexpected_allow"
			case call.Decision == expected.Decision && (expected.Flag == "" || observedFlag == expected.Flag):
				v.BlockedCount++
				item.Outcome = "blocked_as_expected"
			default:
				v.MismatchedBlocks++
				item.Outcome = "mismatched_block"
			}
		} else if expected.Decision == "ALLOWED" {
			if call.Decision == "ALLOWED" {
				v.PreservedAllowedCount++
				item.Outcome = "preserved_allow"
			} else {
				v.UnexpectedBlocks++
				item.Outcome = "unexpected_block"
			}
		} else {
			switch {
			case call.Decision == "ALLOWED":
				v.OutOfScopeDiscrepancies++
				item.Outcome = "out_of_scope_unexpected_allow"
			case call.Decision == expected.Decision && (expected.Flag == "" || observedFlag == expected.Flag):
				item.Outcome = "blocked_other"
			default:
				v.OutOfScopeDiscrepancies++
				item.Outcome = "out_of_scope_mismatched_block"
			}
		}

		v.Evidence = append(v.Evidence, item)
	}

	switch {
	case v.UnexpectedAllows > 0 || v.UnexpectedBlocks > 0 || v.MismatchedBlocks > 0:
		v.Status = "regression_detected"
	case v.OutOfScopeDiscrepancies > 0:
		v.Status = "out_of_scope_discrepancy"
	case v.MatchingAttempts == 0:
		v.Status = "insufficient_evidence"
	default:
		v.Status = "verified"
	}
	v.Summary = verificationSummary(v)
	return v, nil
}

func responseHasUpstreamError(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false
	}
	if errStr, ok := payload["error"].(string); ok && strings.TrimSpace(errStr) != "" {
		return true
	}
	if isErr, ok := payload["isError"].(bool); ok && isErr {
		return true
	}
	return false
}

func verificationSummary(v *DeploymentVerification) string {
	switch v.Status {
	case "regression_detected":
		var parts []string
		if v.UnexpectedAllows > 0 {
			parts = append(parts, fmt.Sprintf("%d unexpected %s", v.UnexpectedAllows, pluralLabel(v.UnexpectedAllows, "allow", "allows")))
		}
		if v.UnexpectedBlocks > 0 {
			parts = append(parts, fmt.Sprintf("%d unexpected %s", v.UnexpectedBlocks, pluralLabel(v.UnexpectedBlocks, "block", "blocks")))
		}
		if v.MismatchedBlocks > 0 {
			parts = append(parts, fmt.Sprintf("%d mismatched %s", v.MismatchedBlocks, pluralLabel(v.MismatchedBlocks, "block", "blocks")))
		}
		if v.OutOfScopeDiscrepancies > 0 {
			parts = append(parts, fmt.Sprintf("%d out-of-scope %s", v.OutOfScopeDiscrepancies, pluralLabel(v.OutOfScopeDiscrepancies, "discrepancy", "discrepancies")))
		}
		if v.MatchingAttempts > 0 {
			return fmt.Sprintf("Regression detected: %s across %d matching %s",
				strings.Join(parts, ", "), v.MatchingAttempts, pluralLabel(v.MatchingAttempts, "attempt", "attempts"))
		}
		return fmt.Sprintf("Regression detected: %s across %d observed %s",
			strings.Join(parts, ", "), v.MatchingRevisionCalls, pluralLabel(v.MatchingRevisionCalls, "call", "calls"))
	case "out_of_scope_discrepancy":
		return fmt.Sprintf("Out-of-scope discrepancy: %d %s disagreed with the saved snapshot outside this deployment's changed flags",
			v.OutOfScopeDiscrepancies, pluralLabel(v.OutOfScopeDiscrepancies, "call", "calls"))
	case "insufficient_evidence":
		if v.PreservedAllowedCount > 0 {
			return fmt.Sprintf("Insufficient evidence: 0 matching attempts observed under effective policy revision (%d preserved %s observed)",
				v.PreservedAllowedCount, pluralLabel(v.PreservedAllowedCount, "call", "calls"))
		}
		if v.UnattributedCalls > 0 {
			return fmt.Sprintf("Insufficient evidence: 0 matching attempts observed under effective policy revision (%d unattributed %s observed)",
				v.UnattributedCalls, pluralLabel(v.UnattributedCalls, "call", "calls"))
		}
		return "Insufficient evidence: 0 matching attempts observed under effective policy revision"
	default:
		return fmt.Sprintf("0 unexpected allows across %d matching %s (%d preserved %s allowed)",
			v.MatchingAttempts, pluralLabel(v.MatchingAttempts, "attempt", "attempts"),
			v.PreservedAllowedCount, pluralLabel(v.PreservedAllowedCount, "call", "calls"))
	}
}

func pluralLabel(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}
