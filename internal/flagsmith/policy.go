package flagsmith

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

type ToolDecision struct {
	Decision          string
	Flag              string
	Snapshot          any
	Reason            string
	BlockResponse     map[string]any
	ExperimentVariant string `json:"experiment_variant,omitempty"`
}

func EvaluateToolPolicy(tool string, eval *EvalResult, evalErr error, hidden bool, count int, args, traits map[string]any, summary *EnvironmentSummary) ToolDecision {
	var result ToolDecision
	killFlag := "tool_" + tool
	var flags map[string]FlagEval
	if eval != nil {
		flags = eval.Flags
	}
	kill, hasKill := flags[killFlag]
	if hidden || (hasKill && !kill.Enabled) {
		result.setPolicy(killFlag, map[string]bool{"enabled": false})
		message := fmt.Sprintf("Tool %s is currently disabled by Flagsmith kill switch. Do not retry; escalate or inform the user cleanly.", tool)
		return result.block("BLOCKED_KILL_SWITCH", message, map[string]any{"message": message, "flag": killFlag})
	}
	if evalErr != nil {
		message := "Unable to evaluate tool policy. No action was taken."
		return result.block("BLOCKED_EVALUATION_ERROR", message, map[string]any{"message": message})
	}

	result.Decision = "ALLOWED"
	if hasKill {
		result.setPolicy(killFlag, kill)
	}
	// The kill switch wins first. A matched VIP override wins over any
	// experiment, which in turn wins over the ordinary resolved tool policy.
	policyFlag := "policy_" + tool
	flag := flags[policyFlag]
	var experimentCap *int
	var policy ToolPolicyConfig
	var snapshot any
	var matches []string
	if eval != nil {
		matches = eval.MatchedSegments
	}
	vip := protectedVIPOverride(summary, policyFlag, matches)
	if experiment := flags[ExperimentTransferFlag]; tool == "transfer_funds" &&
		traits[ExperimentCohortTrait] == ExperimentTransferCohort && experiment.Enabled {
		variant, err := experiment.ExperimentPolicy()
		switch {
		case err != nil && vip == nil:
			return result.invalid(ExperimentTransferFlag, experiment)
		case err == nil:
			result.ExperimentVariant = variant.VariantName
			if vip == nil {
				policyFlag, flag = ExperimentTransferFlag, experiment
				policy, snapshot, experimentCap = variant.ToolPolicyConfig, variant, variant.MaxActionsPerRun
			}
		}
	}
	if vip != nil {
		flag = vip.FlagEval
	}

	if flag.Enabled {
		if snapshot == nil {
			var err error
			policy, err = flag.ToolPolicy()
			if err != nil {
				return result.invalid(policyFlag, flag)
			}
			snapshot = policy
		}
		result.setPolicy(policyFlag, snapshot)
		env, _ := traits["env"].(string)
		env = strings.ToLower(strings.TrimSpace(env))
		if slices.Contains(policy.BlockedEnvs, env) {
			return result.block("BLOCKED_REMOTE_CONFIG", policy.FallbackMessage, map[string]any{
				"flag": policyFlag, "blocked_env": env, "fallback_message": policy.FallbackMessage,
			})
		}
		amount := ActionAmount(args, traits)
		if policy.MaxAmount != nil && amount > *policy.MaxAmount {
			return result.block("BLOCKED_REMOTE_CONFIG", policy.FallbackMessage, map[string]any{
				"flag": policyFlag, "requested_amount": amount, "max_amount": *policy.MaxAmount,
				"fallback_message": policy.FallbackMessage,
			})
		}
	}

	// Apply the stricter positive action cap after the selected tool policy.
	const capFlag = "agent_guardrails"
	if tool != "send_message" {
		limit := 0
		limitFlag := capFlag
		if guard := flags[capFlag]; guard.Enabled {
			config, err := guard.AgentGuardrails()
			if err != nil {
				return result.invalid(capFlag, guard)
			}
			limit = config.MaxActionsPerRun
			if result.Flag == "" {
				result.setPolicy(capFlag, config)
			}
		}
		if experimentCap != nil && *experimentCap > 0 && (limit == 0 || *experimentCap < limit) {
			limit, limitFlag = *experimentCap, ExperimentTransferFlag
		}
		if limit > 0 && count >= limit {
			if limitFlag == capFlag {
				result.setPolicy(capFlag, AgentGuardrailsConfig{MaxActionsPerRun: limit})
			}
			message := "The run reached its action limit. Send a final message or escalate."
			return result.block("BLOCKED_RATE_LIMIT", message, map[string]any{
				"message": message, "flag": limitFlag, "max_actions_per_run": limit,
			})
		}
	}
	return result
}

func protectedVIPOverride(summary *EnvironmentSummary, flag string, matches []string) *FeatureOverride {
	if summary == nil || !slices.Contains(matches, vipSegment) {
		return nil
	}
	for _, override := range summary.Overrides {
		if override.FeatureName == flag && override.SegmentName == vipSegment {
			return &override
		}
	}
	return nil
}

func (d *ToolDecision) setPolicy(flag string, snapshot any) {
	d.Flag, d.Snapshot = flag, snapshot
}

func (d ToolDecision) invalid(flag string, value FlagEval) ToolDecision {
	d.setPolicy(flag, value)
	message := "Tool policy configuration is invalid. No action was taken."
	return d.block("BLOCKED_EVALUATION_ERROR", message, map[string]any{"message": message, "flag": flag})
}

func (d ToolDecision) block(decision, reason string, body map[string]any) ToolDecision {
	d.Decision, d.Reason = decision, reason
	body["blocked"], body["decision"] = true, decision
	d.BlockResponse = body
	return d
}

// ExperimentIdentity keeps cohort assignment stable across executions of the same account.
func ExperimentIdentity(recordID string) string {
	// This prefix gives the fixed workload an even split in the fixture and demo environment.
	return "exp-cohort-354-" + recordID
}

func ScopedIdentity(agentID, taskID, runID string) string {
	if agentID == "" {
		agentID = "finance-bot"
	}
	if taskID == "" {
		taskID = runID
	}
	return fmt.Sprintf("%s:task-%s", agentID, taskID)
}

func ActionAmount(args, traits map[string]any) float64 {
	if amount, ok := Numeric(args["amount"]); ok {
		return amount
	}
	amount, _ := Numeric(traits["amount"])
	return amount
}

func Numeric(value any) (float64, bool) {
	switch number := value.(type) {
	case float64:
		return number, true
	case json.Number:
		f, err := number.Float64()
		return f, err == nil
	case int:
		return float64(number), true
	default:
		return 0, false
	}
}

func (s *EnvironmentSummary) ToolHidden(tool string) bool {
	name := "tool_" + tool
	flag, exists := s.Flags[name]
	return exists && !flag.Enabled && !slices.ContainsFunc(s.Overrides, func(override FeatureOverride) bool {
		return override.FeatureName == name && override.Enabled
	})
}

func MatchedSegment(summary *EnvironmentSummary, name string, flag FlagEval, matches []string) *string {
	if summary == nil {
		return nil
	}
	if vip := protectedVIPOverride(summary, name, matches); vip != nil {
		return &vip.SegmentName
	}
	var best *FeatureOverride
	for _, override := range summary.Overrides {
		if override.FeatureName == name && slices.Contains(matches, override.SegmentName) &&
			(best == nil || override.Priority < best.Priority) {
			best = &override
		}
	}
	if best == nil || best.Enabled != flag.Enabled || best.StringValue != flag.StringValue {
		return nil
	}
	return &best.SegmentName
}
