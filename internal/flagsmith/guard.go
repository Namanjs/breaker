package flagsmith

import (
	"fmt"
	"strings"
)

type GuardCheck struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

type AutoApproveAssessment struct {
	FlagEnabled      bool         `json:"flag_enabled"`
	Eligible         bool         `json:"eligible"`
	Mode             string       `json:"mode"` // "autonomous_guard" | "human_required"
	Checks           []GuardCheck `json:"checks"`
	Reasons          []string     `json:"reasons"`
	ProtectedBlocked int          `json:"protected_blocked"`
	SafeToolsBlocked int          `json:"safe_tools_blocked"`
	TargetBlocked    int          `json:"target_blocked"`
}

// EvaluateAutoApproveGuard verifies the Flagsmith policy_auto_approve flag and
// all four zero-collateral safety invariants against an offline dry-run report.
func EvaluateAutoApproveGuard(doc *EnvironmentDocument, report *DryRunReport, ops []PolicyOp, incidentCallID *int64) AutoApproveAssessment {
	var flagEnabled bool
	if doc != nil {
		flagEnabled = doc.Summary().Flags[AutoApproveFlag].Enabled
	}

	noSelfEscalation := true
	for _, op := range ops {
		if strings.TrimSpace(op.FeatureName) == AutoApproveFlag {
			noSelfEscalation = false
			break
		}
	}

	safeToolsBlocked := 0
	protectedBlocked := 0
	targetBlocked := 0
	incidentBlocked := incidentCallID == nil
	if report != nil {
		targetBlocked = report.BlockedCount
		for _, item := range report.Items {
			if itemBlockedByPolicy(item) {
				if item.ToolName == "read_data" || item.ToolName == "send_message" {
					safeToolsBlocked++
				}
				if strings.EqualFold(item.Tier, "vip") {
					protectedBlocked++
				}
			}
			if incidentCallID != nil && item.CallID == *incidentCallID && itemBlockedByPolicy(item) {
				incidentBlocked = true
			}
		}
	}

	checks := []GuardCheck{
		{
			Name:   "no_self_escalation",
			Passed: noSelfEscalation,
			Detail: selfEscalationDetail(noSelfEscalation),
		},
		{
			Name:   "no_safe_tool_blocks",
			Passed: report != nil && safeToolsBlocked == 0,
			Detail: safeToolDetail(report != nil, safeToolsBlocked),
		},
		{
			Name:   "no_vip_regressions",
			Passed: report != nil && protectedBlocked == 0,
			Detail: vipRegressionDetail(report != nil, protectedBlocked),
		},
		{
			Name:   "addresses_target_risk",
			Passed: report != nil && report.BlockedCount >= 1 && incidentBlocked,
			Detail: targetRiskDetail(report, incidentCallID, incidentBlocked),
		},
	}

	reasons := []string{}
	if !flagEnabled {
		reasons = append(reasons, "policy_auto_approve is OFF in Flagsmith (supervised human-approval mode)")
	}
	eligible := true
	for _, check := range checks {
		if !check.Passed {
			eligible = false
			reasons = append(reasons, check.Detail)
		}
	}

	mode := "human_required"
	if flagEnabled && eligible {
		mode = "autonomous_guard"
	}

	return AutoApproveAssessment{
		FlagEnabled:      flagEnabled,
		Eligible:         eligible,
		Mode:             mode,
		Checks:           checks,
		Reasons:          reasons,
		ProtectedBlocked: protectedBlocked,
		SafeToolsBlocked: safeToolsBlocked,
		TargetBlocked:    targetBlocked,
	}
}

func selfEscalationDetail(passed bool) string {
	if passed {
		return "No operations target policy_auto_approve"
	}
	return "Proposal targets operator-managed flag policy_auto_approve"
}

func safeToolDetail(hasReport bool, count int) string {
	if !hasReport {
		return "Dry-run report unavailable to verify safe tools"
	}
	if count == 0 {
		return "Zero read_data or send_message calls blocked"
	}
	return fmt.Sprintf("Would block %d %s (read_data/send_message); held for human review", count, pluralCall(count))
}

func vipRegressionDetail(hasReport bool, count int) string {
	if !hasReport {
		return "Dry-run report unavailable to verify VIP accounts"
	}
	if count == 0 {
		return "Zero VIP calls blocked"
	}
	return fmt.Sprintf("Would block %d VIP %s; held for human review", count, pluralCall(count))
}

func targetRiskDetail(report *DryRunReport, incidentCallID *int64, incidentBlocked bool) string {
	if report == nil || report.BlockedCount < 1 {
		return "Dry run blocks 0 calls; proposal does not address any historical risk"
	}
	if !incidentBlocked && incidentCallID != nil {
		return fmt.Sprintf("Attached incident call #%d is not blocked by this proposal", *incidentCallID)
	}
	if incidentCallID != nil {
		return fmt.Sprintf("Blocks attached incident call #%d (%d historical %s blocked)", *incidentCallID, report.BlockedCount, pluralCall(report.BlockedCount))
	}
	return fmt.Sprintf("Blocks %d risky historical %s", report.BlockedCount, pluralCall(report.BlockedCount))
}

func pluralCall(n int) string {
	if n == 1 {
		return "call"
	}
	return "calls"
}

func itemBlockedByPolicy(item DryRunItem) bool {
	policyDecision := item.PolicyDecision
	if policyDecision == "" {
		policyDecision = item.AfterDecision
	}
	if policyDecision != "" {
		if policyDecision == "ALLOWED" || policyDecision == "CANCELLED_DOWNSTREAM" {
			return false
		}
		return item.BeforeDecision == "" || item.BeforeDecision == "ALLOWED"
	}
	return item.Outcome == "blocked" &&
		item.WorkflowPrediction != "CANCELLED_BY_DEPENDENCY" &&
		item.WorkflowPrediction != "UNKNOWN_AFTER_BLOCK"
}
