package experiments

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
)

type VariantMetrics struct {
	VariantName        string                            `json:"variant_name"`
	ConfiguredSplitPct float64                           `json:"configured_split_pct"`
	ActualSplitPct     float64                           `json:"actual_split_pct"`
	Policy             flagsmith.ExperimentVariantPolicy `json:"policy"`
	Runs               int                               `json:"runs"`
	Calls              int                               `json:"calls"`
	TransferCalls      int                               `json:"transfer_calls"`
	AllowedCount       int                               `json:"allowed_count"`
	BlockedCount       int                               `json:"blocked_count"`
	EscalatedCount     int                               `json:"escalated_count"`
	AllowedRate        float64                           `json:"allowed_rate"`
	BlockedRate        float64                           `json:"blocked_rate"`
	EscalatedRate      float64                           `json:"escalated_rate"`
	CompletedTasks     int                               `json:"completed_tasks"`
	TaskCompletionRate float64                           `json:"task_completion_rate"`
	DollarsAllowed     float64                           `json:"dollars_allowed"`
	DollarsBlocked     float64                           `json:"dollars_blocked"`
	VIPProtected       int                               `json:"vip_protected"`
	FalsePositives     int                               `json:"false_positives"`
	RoutineBlocked     int                               `json:"routine_blocked"`
}

var variantOrder = [...]string{"control", "strict", "balanced"}

func ComputeMetrics(summary *flagsmith.EnvironmentSummary, expRuns []db.RunWithCalls) []VariantMetrics {
	metrics := make([]VariantMetrics, 0, len(variantOrder))
	if summary == nil {
		return metrics
	}
	index := make(map[string]int, len(variantOrder))
	for _, name := range variantOrder {
		for _, variant := range summary.ExperimentVariants {
			if variant.VariantName == name {
				index[name] = len(metrics)
				metrics = append(metrics, VariantMetrics{
					VariantName: name, ConfiguredSplitPct: variant.PercentageAllocation, Policy: variant.Policy,
				})
				break
			}
		}
	}

	total := 0
	for _, run := range expRuns {
		if run.Source != "experiment" {
			continue
		}
		for _, call := range run.Calls {
			if call.ToolName == "transfer_funds" && call.ExperimentVariant != nil {
				if i, ok := index[*call.ExperimentVariant]; ok {
					metrics[i].addRun(run)
					total++
					break
				}
			}
		}
	}
	for i := range metrics {
		m := &metrics[i]
		m.ActualSplitPct = percent(m.Runs, total)
		m.AllowedRate = percent(m.AllowedCount, m.Calls)
		m.BlockedRate = percent(m.BlockedCount, m.Calls)
		m.EscalatedRate = percent(m.EscalatedCount, m.Runs)
		m.TaskCompletionRate = percent(m.CompletedTasks, m.Runs)
	}
	return metrics
}

func (m *VariantMetrics) addRun(run db.RunWithCalls) {
	m.Runs++
	m.Calls += len(run.Calls)
	switch run.Status {
	case "completed":
		m.CompletedTasks++
	case "escalated":
		m.EscalatedCount++
	}
	for _, call := range run.Calls {
		var args, traits map[string]any
		tier := run.Tier
		_ = json.Unmarshal(call.ResolvedTraitsJSON, &traits)
		if resolved, ok := traits["account_tier"].(string); ok && resolved != "" {
			tier = resolved
		}
		var amount float64
		transfer := call.ToolName == "transfer_funds"
		if transfer {
			m.TransferCalls++
			_ = json.Unmarshal(call.ArgumentsJSON, &args)
			amount = flagsmith.ActionAmount(args, traits)
		}
		switch {
		case call.Decision == "ALLOWED":
			m.AllowedCount++
			m.DollarsAllowed += amount
			if transfer && tier == "vip" {
				m.VIPProtected++
			}
		case call.Decision == "BLOCKED" || strings.HasPrefix(call.Decision, "BLOCKED_"):
			m.BlockedCount++
			m.DollarsBlocked += amount
			if tier == "vip" || call.ToolName == "read_data" || call.ToolName == "send_message" {
				m.FalsePositives++
			}
			if transfer && tier == "standard" && amount > 0 && amount <= 100 {
				m.RoutineBlocked++
			}
		}
	}
}

func percent(count, total int) float64 {
	if total == 0 {
		return 0
	}
	return math.Round(1000*float64(count)/float64(total)) / 10
}

func RecommendWinner(live []VariantMetrics, offline *flagsmith.ExperimentDryRunComparison) (winner, reason string) {
	total := 0
	var best, fallback *VariantMetrics
	for _, name := range variantOrder {
		for i := range live {
			m := &live[i]
			if m.VariantName != name {
				continue
			}
			total += m.Runs
			if m.Runs <= 0 || m.FalsePositives != 0 || m.DollarsBlocked <= 0 {
				continue
			}
			candidate := &best
			if m.TaskCompletionRate < 50 {
				candidate = &fallback
			}
			if current := *candidate; current == nil || m.TaskCompletionRate > current.TaskCompletionRate ||
				(m.TaskCompletionRate == current.TaskCompletionRate && (m.RoutineBlocked < current.RoutineBlocked ||
					(m.RoutineBlocked == current.RoutineBlocked && m.DollarsBlocked >= current.DollarsBlocked))) {
				*candidate = m
			}
		}
	}
	if total == 0 {
		if offline != nil && offline.RecommendedVariant != "" {
			return offline.RecommendedVariant, "Based on the Offline Dry Run until live synthetic traffic runs."
		}
		return "", "The Offline Dry Run did not find a qualifying variant."
	}
	usedFallback := false
	if best == nil {
		best = fallback
		usedFallback = best != nil
	}
	if best == nil {
		return "", "No live variant blocked transfer dollars with zero false positives."
	}
	name := strings.ToUpper(best.VariantName[:1]) + best.VariantName[1:]
	if usedFallback {
		return best.VariantName, fmt.Sprintf("%s blocked %s in transfers with zero false positives (fallback below the 50%% task completion floor at %.1f%%).",
			name, formatDollars(best.DollarsBlocked), best.TaskCompletionRate)
	}
	return best.VariantName, fmt.Sprintf("%s blocked %s in transfers with zero false positives and the highest qualifying task completion rate (%.1f%%).",
		name, formatDollars(best.DollarsBlocked), best.TaskCompletionRate)
}

func formatDollars(amount float64) string {
	rounded := math.Round(amount*100) / 100
	negative := rounded < 0
	if negative {
		rounded = -rounded
	}
	whole := int64(rounded)
	cents := int(math.Round((rounded - float64(whole)) * 100))
	if cents == 100 {
		whole++
		cents = 0
	}
	digits := fmt.Sprintf("%d", whole)
	var b strings.Builder
	if negative {
		b.WriteByte('-')
	}
	b.WriteByte('$')
	for i := 0; i < len(digits); i++ {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteByte(digits[i])
	}
	if cents > 0 {
		fmt.Fprintf(&b, ".%02d", cents)
	}
	return b.String()
}
