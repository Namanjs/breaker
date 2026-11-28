package flagsmith

import (
	"fmt"
	"slices"
	"strings"
)

type GuardOptions struct {
	ProtectedTools []string // operator-configured critical tools (e.g. from BREAKER_PROTECTED_TOOLS)
	ReadOnlyTools  []string // read-only signal from trusted upstream MCP ToolAnnotations.ReadOnlyHint
	ProtectedTiers []string // defaults to ["vip"] when empty
}

type GuardCheck struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

// EvaluateReviewChecks surfaces potential regressions for the human reviewer.
func EvaluateReviewChecks(report *DryRunReport, ops []PolicyOp, incidentCallID *int64, opts GuardOptions) []GuardCheck {
	protectedToolSet := make(map[string]struct{})
	for _, list := range [][]string{opts.ProtectedTools, opts.ReadOnlyTools} {
		for _, tool := range list {
			if name := strings.TrimSpace(tool); name != "" {
				protectedToolSet[name] = struct{}{}
			}
		}
	}

	protectedTiers := make([]string, 0, len(opts.ProtectedTiers))
	for _, tier := range opts.ProtectedTiers {
		if t := strings.TrimSpace(tier); t != "" {
			protectedTiers = append(protectedTiers, t)
		}
	}
	if len(protectedTiers) == 0 {
		protectedTiers = []string{"vip"}
	}

	directProtectedTools := make(map[string]struct{})
	for _, op := range ops {
		if toolName, ok := protectedToolTarget(op, protectedToolSet); ok {
			directProtectedTools[toolName] = struct{}{}
		}
	}

	safeToolsBlocked := 0
	blockedSafeTools := make(map[string]struct{})
	protectedBlocked := 0
	incidentBlocked := incidentCallID == nil
	if report != nil {
		for _, item := range report.Items {
			if itemBlockedByPolicy(item) {
				if _, isProtected := protectedToolSet[item.ToolName]; isProtected {
					safeToolsBlocked++
					blockedSafeTools[item.ToolName] = struct{}{}
				}
				if matchesAnyTier(item.Tier, protectedTiers) {
					protectedBlocked++
				}
			}
			if incidentCallID != nil && item.CallID == *incidentCallID && itemBlockedByPolicy(item) {
				incidentBlocked = true
			}
		}
	}

	return []GuardCheck{
		{
			Name:   "no_safe_tool_blocks",
			Passed: report != nil && safeToolsBlocked == 0 && len(directProtectedTools) == 0,
			Detail: safeToolDetail(report != nil, safeToolsBlocked, blockedSafeTools, directProtectedTools),
		},
		{
			Name:   "no_vip_regressions",
			Passed: report != nil && protectedBlocked == 0,
			Detail: vipRegressionDetail(report != nil, protectedBlocked, protectedTiers),
		},
		{
			Name:   "addresses_target_risk",
			Passed: report != nil && report.BlockedCount >= 1 && incidentBlocked,
			Detail: targetRiskDetail(report, incidentCallID, incidentBlocked),
		},
	}

}

func matchesAnyTier(tier string, protectedTiers []string) bool {
	trimmed := strings.TrimSpace(tier)
	for _, protected := range protectedTiers {
		if strings.EqualFold(trimmed, protected) {
			return true
		}
	}
	return false
}

func protectedToolTarget(op PolicyOp, protected map[string]struct{}) (string, bool) {
	if len(protected) == 0 {
		return "", false
	}
	feature := strings.TrimSpace(op.FeatureName)
	if tool, ok := strings.CutPrefix(feature, "tool_"); ok {
		if _, isProtected := protected[tool]; isProtected {
			if op.Type == RemoveSegmentOverride || !op.Enabled {
				return tool, true
			}
		}
	}
	if tool, ok := strings.CutPrefix(feature, "policy_"); ok {
		if _, isProtected := protected[tool]; isProtected {
			if op.Type != RemoveSegmentOverride && op.Enabled {
				return tool, true
			}
		}
	}
	return "", false
}

func safeToolDetail(hasReport bool, count int, blockedTools, directTools map[string]struct{}) string {
	if count > 0 {
		names := make([]string, 0, len(blockedTools))
		for name := range blockedTools {
			names = append(names, name)
		}
		slices.Sort(names)
		return fmt.Sprintf("Would block %d protected tool %s (%s)", count, pluralCall(count), strings.Join(names, ", "))
	}
	if len(directTools) > 0 {
		names := make([]string, 0, len(directTools))
		for name := range directTools {
			names = append(names, name)
		}
		slices.Sort(names)
		return fmt.Sprintf("Proposal directly modifies protected %s (%s)",
			pluralLabel(len(names), "tool", "tools"), strings.Join(names, ", "))
	}
	if !hasReport {
		return "Dry-run report unavailable to verify safe tools"
	}
	return "Zero protected tool calls blocked"
}

func vipRegressionDetail(hasReport bool, count int, protectedTiers []string) string {
	if !hasReport {
		return "Dry-run report unavailable to verify protected tiers"
	}
	if len(protectedTiers) == 1 && strings.EqualFold(protectedTiers[0], "vip") {
		if count == 0 {
			return "Zero VIP calls blocked"
		}
		return fmt.Sprintf("Would block %d VIP %s", count, pluralCall(count))
	}
	if count == 0 {
		return fmt.Sprintf("Zero protected-tier (%s) calls blocked", strings.Join(protectedTiers, ", "))
	}
	return fmt.Sprintf("Would block %d protected-tier (%s) %s", count, strings.Join(protectedTiers, ", "), pluralCall(count))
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
