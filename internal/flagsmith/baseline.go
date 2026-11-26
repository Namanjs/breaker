package flagsmith

import (
	"context"
	"fmt"
	"slices"
	"time"
)

const (
	transferTool    = "tool_transfer_funds"
	transferPolicy  = "policy_transfer_funds"
	infraTool       = "tool_modify_infra"
	autoApproveFlag = AutoApproveFlag
	vipSegment      = "vip_accounts"
	standardSegment = "standard_accounts"
	rolloutSegment  = "rollout_20_pct"
)

const experimentControl = `{"variant_name":"control","max_amount":500,"fallback_message":"Transfer exceeds $500 control cap. Escalate to finance-ops."}`
const experimentStrict = `{"variant_name":"strict","max_amount":50,"fallback_message":"Strict experiment policy: transfers over $50 require human finance review."}`
const experimentBalanced = `{"variant_name":"balanced","max_amount":150,"max_actions_per_run":3,"fallback_message":"Balanced experiment policy: transfers over $150 require finance review."}`

func (m *ManagementClient) EnsureBaselineSchema(ctx context.Context) (*EnvironmentSummary, error) {
	_, doc, err := m.edge.FetchEnvironmentDocument(ctx)
	if err != nil {
		return nil, fmt.Errorf("discover Flagsmith environment: %w", err)
	}
	projectID, envID, envKey := doc.Project.ID, doc.ID, doc.APIKey

	segmentIDs := make(map[string]int)
	for _, segment := range []struct{ name, operator, property, value string }{
		{vipSegment, "EQUAL", "account_tier", "vip"},
		{standardSegment, "EQUAL", "account_tier", "standard"},
		{rolloutSegment, "PERCENTAGE_SPLIT", "", "20"},
		{"prod_env", "EQUAL", "env", "prod"},
	} {
		id, err := m.EnsureSegment(ctx, projectID, segment.name, segment.operator, segment.property, segment.value)
		if err != nil {
			return nil, err
		}
		segmentIDs[segment.name] = id
	}

	defaultTransfer := `{"max_amount":500,"fallback_message":"Transfer exceeds automated cap. Escalate to finance-ops."}`
	vipTransfer := `{"max_amount":250,"fallback_message":"VIP transfers over $250 require expedited human finance approval."}`
	infraPolicy := `{"blocked_envs":["prod"],"fallback_message":"Production infrastructure changes require human SRE approval. Escalate to on-call."}`
	guardrails := `{"max_actions_per_run":6}`
	defaults := []struct {
		name    string
		enabled bool
		value   *string
	}{
		{"tool_read_data", true, nil},
		{"tool_send_message", true, nil},
		{transferTool, true, nil},
		{infraTool, false, nil},
		{transferPolicy, true, &defaultTransfer},
		{"policy_modify_infra", true, &infraPolicy},
		{"agent_guardrails", true, &guardrails},
		{autoApproveFlag, false, nil},
	}
	featureIDs := make(map[string]int)
	for _, flag := range defaults {
		id, err := m.EnsureFeature(ctx, projectID, envKey, flag.name, flag.enabled, flag.value)
		if err != nil {
			return nil, err
		}
		featureIDs[flag.name] = id
	}

	control := experimentControl
	options := []managementOption{
		{Type: "unicode", Value: experimentStrict, DefaultPercentage: 33},
		{Type: "unicode", Value: experimentBalanced, DefaultPercentage: 33},
	}
	if _, err := m.ensureFeature(ctx, projectID, envKey, ExperimentTransferFlag, true, &control, options); err != nil {
		return nil, err
	}

	if err := m.removeSegmentOverrides(ctx, envID, featureIDs[transferTool], 0); err != nil {
		return nil, err
	}
	if err := m.removeSegmentOverrides(ctx, envID, featureIDs[autoApproveFlag], 0); err != nil {
		return nil, err
	}
	if err := m.RemoveSegmentOverride(ctx, envID, featureIDs[transferPolicy], segmentIDs[standardSegment]); err != nil {
		return nil, err
	}
	overrides := []struct {
		feature string
		segment string
		value   *string
	}{
		{infraTool, rolloutSegment, nil},
		{transferPolicy, vipSegment, &vipTransfer},
	}
	for _, override := range overrides {
		err := m.upsertSegmentOverride(ctx, envID, featureIDs[override.feature], segmentIDs[override.segment], 0, true, override.value)
		if err != nil {
			return nil, fmt.Errorf("set %s override on %s: %w", override.feature, override.segment, err)
		}
	}

	// A changed timestamp can represent an intermediate write. Wait for Edge
	// to show the entire baseline, which also supports a no-op second setup.
	_, synced, err := m.edge.waitForDocument(ctx, 12*time.Second, func(doc *EnvironmentDocument) bool {
		summary := doc.Summary()
		if !matchesFlag(summary.Flags[ExperimentTransferFlag], true, &control) || !baselineExperimentSplit(summary.ExperimentVariants) {
			return false
		}
		for _, flag := range defaults {
			actual, ok := summary.Flags[flag.name]
			if !ok || !matchesFlag(actual, flag.enabled, flag.value) {
				return false
			}
		}
		matchedSegments := 0
		for _, segment := range summary.Segments {
			if id, exists := segmentIDs[segment.Name]; exists && id == segment.ID {
				matchedSegments++
			}
		}
		if matchedSegments != len(segmentIDs) {
			return false
		}
		matchedOverrides := 0
		for _, actual := range summary.Overrides {
			if actual.FeatureName == transferTool || actual.FeatureName == autoApproveFlag || (actual.FeatureName == transferPolicy && actual.SegmentName == standardSegment) {
				return false
			}
			for _, expected := range overrides {
				if actual.FeatureName == expected.feature && actual.SegmentName == expected.segment &&
					actual.Priority == 0 && matchesFlag(actual.FlagEval, true, expected.value) {
					matchedOverrides++
				}
			}
		}
		return matchedOverrides == len(overrides)
	})
	if synced == nil {
		return nil, err
	}
	return synced.Summary(), err
}

func baselineExperimentSplit(variants []ExperimentVariantSummary) bool {
	for name, percentage := range map[string]float64{"control": 34, "strict": 33, "balanced": 33} {
		if !slices.ContainsFunc(variants, func(v ExperimentVariantSummary) bool {
			return v.VariantName == name && v.PercentageAllocation == percentage
		}) {
			return false
		}
	}
	return true
}

func matchesFlag(flag FlagEval, enabled bool, value *string) bool {
	if flag.Enabled != enabled {
		return false
	}
	if value == nil {
		return flag.Value == nil
	}
	actual, ok := flag.Value.(string)
	return ok && actual == *value
}

type VerifyReport struct {
	ProjectID              int                        `json:"project_id"`
	EnvironmentID          int                        `json:"environment_id"`
	EnvironmentAPIKey      string                     `json:"-"`
	UpdatedAt              string                     `json:"updated_at"`
	FlagCount              int                        `json:"flag_count"`
	SegmentCount           int                        `json:"segment_count"`
	EdgeEvaluation         *EvalResult                `json:"edge_evaluation"`
	OfflineEvaluation      *EvalResult                `json:"offline_evaluation"`
	ManagementFeatureCount int                        `json:"management_feature_count"`
	ManagementSegmentCount int                        `json:"management_segment_count"`
	ExperimentVariant      string                     `json:"experiment_variant"`
	ExperimentVariants     []ExperimentVariantSummary `json:"experiment_variants"`
}

func (m *ManagementClient) VerifyLive(ctx context.Context) (*VerifyReport, error) {
	raw, doc, err := m.edge.FetchEnvironmentDocument(ctx)
	if err != nil {
		return nil, fmt.Errorf("discover Flagsmith environment: %w", err)
	}
	const identifier = "breaker-verify:smoke-1"
	traits := map[string]any{"agent_id": "finance-bot", "env": "prod", "account_tier": "vip", "experiment_cohort": "transfer_policy"}
	remote, err := m.edge.EvaluateIdentity(ctx, identifier, traits)
	if err != nil {
		return nil, fmt.Errorf("Edge identity evaluation: %w", err)
	}
	features, err := listManagement[Feature](ctx, m, projectPath(doc.Project.ID, "features"))
	if err != nil {
		return nil, fmt.Errorf("verify Management API feature access: %w", err)
	}
	segments, err := listManagement[SegmentSummary](ctx, m, projectPath(doc.Project.ID, "segments"))
	if err != nil {
		return nil, fmt.Errorf("verify Management API segment access: %w", err)
	}
	client, err := NewOfflineClient(raw)
	if err != nil {
		return nil, err
	}
	defer client.Close(ctx)
	local, err := EvaluateOffline(ctx, client, identifier, traits)
	if err != nil {
		return nil, fmt.Errorf("SDK offline identity evaluation: %w", err)
	}
	variants := doc.Summary().ExperimentVariants
	if !baselineExperimentSplit(variants) {
		return nil, fmt.Errorf("%s is missing its configured 34/33/33 split", ExperimentTransferFlag)
	}
	remoteExperiment := remote.Flags[ExperimentTransferFlag]
	localExperiment := local.Flags[ExperimentTransferFlag]
	policy, err := localExperiment.ExperimentPolicy()
	if err != nil || remoteExperiment.Enabled != localExperiment.Enabled || remoteExperiment.StringValue != localExperiment.StringValue {
		return nil, fmt.Errorf("%s Edge and offline evaluations did not match", ExperimentTransferFlag)
	}
	return &VerifyReport{
		ProjectID: doc.Project.ID, EnvironmentID: doc.ID, EnvironmentAPIKey: doc.APIKey, UpdatedAt: doc.UpdatedAt,
		FlagCount: len(doc.FeatureStates), SegmentCount: len(doc.Project.Segments),
		EdgeEvaluation: remote, OfflineEvaluation: local, ManagementFeatureCount: len(features), ManagementSegmentCount: len(segments),
		ExperimentVariant: policy.VariantName, ExperimentVariants: variants,
	}, nil
}
