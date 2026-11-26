package flagsmith

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

type ToolDecision struct {
	Decision      string
	Flag          string
	Snapshot      any
	Reason        string
	BlockResponse map[string]any
}

func EvaluateToolPolicy(tool string, eval *EvalResult, evalErr error, hidden bool, count int, args, traits map[string]any) ToolDecision {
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
	const capFlag = "agent_guardrails"
	if flag := flags[capFlag]; flag.Enabled && tool != "send_message" {
		config, err := flag.AgentGuardrails()
		if err != nil {
			return result.invalid(capFlag, flag)
		}
		if config.MaxActionsPerRun > 0 && count >= config.MaxActionsPerRun {
			result.setPolicy(capFlag, config)
			message := "The run reached its action limit. Send a final message or escalate."
			return result.block("BLOCKED_RATE_LIMIT", message, map[string]any{
				"message": message, "flag": capFlag, "max_actions_per_run": config.MaxActionsPerRun,
			})
		}
		if !hasKill {
			result.setPolicy(capFlag, config)
		}
	}

	policyFlag := "policy_" + tool
	if flag, exists := flags[policyFlag]; exists && flag.Enabled {
		policy, err := flag.ToolPolicy()
		if err != nil {
			return result.invalid(policyFlag, flag)
		}
		result.setPolicy(policyFlag, policy)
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
	return result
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
