package flagsmith

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"strconv"
	"strings"
)

type EnvironmentDocument struct {
	ID                int                `json:"id"`
	APIKey            string             `json:"api_key"`
	UpdatedAt         string             `json:"updated_at"`
	Project           Project            `json:"project"`
	FeatureStates     []FeatureState     `json:"feature_states"`
	IdentityOverrides []IdentityOverride `json:"identity_overrides,omitempty"`
	Raw               json.RawMessage    `json:"-"`
}

type IdentityOverride struct {
	Identifier       string         `json:"identifier"`
	IdentityFeatures []FeatureState `json:"identity_features"`
}

type Project struct {
	ID       int       `json:"id"`
	Name     string    `json:"name"`
	Segments []Segment `json:"segments"`
}

type Segment struct {
	ID            int             `json:"id"`
	Name          string          `json:"name"`
	Rules         json.RawMessage `json:"rules"`
	FeatureStates []FeatureState  `json:"feature_states"`
}

type Feature struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
}

type FeatureState struct {
	DjangoID                       int                             `json:"django_id,omitempty"`
	FeatureStateUUID               string                          `json:"featurestate_uuid,omitempty"`
	Feature                        Feature                         `json:"feature"`
	Enabled                        bool                            `json:"enabled"`
	Value                          any                             `json:"feature_state_value"`
	FeatureSegment                 *SegmentPriority                `json:"feature_segment"`
	MultivariateFeatureStateValues []MultivariateFeatureStateValue `json:"multivariate_feature_state_values,omitempty"`
}

type MultivariateFeatureStateValue struct {
	ID                        int                        `json:"id,omitempty"`
	MVFSValueUUID             string                     `json:"mv_fs_value_uuid,omitempty"`
	PercentageAllocation      float64                    `json:"percentage_allocation"`
	MultivariateFeatureOption *MultivariateFeatureOption `json:"multivariate_feature_option,omitempty"`
}

type MultivariateFeatureOption struct {
	ID    int `json:"id,omitempty"`
	Value any `json:"value"`
}

type SegmentPriority struct {
	Priority int `json:"priority"`
}

type FlagEval struct {
	Enabled     bool   `json:"enabled"`
	Value       any    `json:"value"`
	StringValue string `json:"string_value"`
}

func flagEval(enabled bool, value any) FlagEval {
	flag := FlagEval{Enabled: enabled, Value: value}
	switch v := value.(type) {
	case string:
		flag.StringValue = v
	case nil:
	default:
		raw, _ := json.Marshal(v) // Values came from JSON.
		flag.StringValue = string(raw)
	}
	return flag
}

type EvalResult struct {
	Flags           map[string]FlagEval `json:"flags"`
	MatchedSegments []string            `json:"matched_segments,omitempty"`
}

type ArgRule struct {
	Field         string `json:"field"`
	AllowedValues []any  `json:"allowed_values,omitempty"`
	BlockedValues []any  `json:"blocked_values,omitempty"`
}

type ToolPolicyConfig struct {
	MaxAmount       *float64  `json:"max_amount,omitempty"`
	BlockedEnvs     []string  `json:"blocked_envs,omitempty"`
	ArgRules        []ArgRule `json:"arg_rules,omitempty"`
	FallbackMessage string    `json:"fallback_message"`
}

type AgentGuardrailsConfig struct {
	MaxActionsPerRun int `json:"max_actions_per_run"`
}

func (f FlagEval) ToolPolicy() (ToolPolicyConfig, error) {
	var value ToolPolicyConfig
	if err := f.decodeConfig(&value); err != nil {
		return ToolPolicyConfig{}, fmt.Errorf("tool policy: %w", err)
	}
	for i := range value.BlockedEnvs {
		value.BlockedEnvs[i] = strings.ToLower(strings.TrimSpace(value.BlockedEnvs[i]))
		if value.BlockedEnvs[i] == "" {
			return ToolPolicyConfig{}, errors.New("tool policy blocked_envs entries must be non-empty")
		}
	}
	for i := range value.ArgRules {
		field := strings.TrimSpace(value.ArgRules[i].Field)
		if field == "" {
			return ToolPolicyConfig{}, fmt.Errorf("tool policy arg_rules[%d] requires a non-empty field", i)
		}
		value.ArgRules[i].Field = field
		if len(value.ArgRules[i].AllowedValues) == 0 && len(value.ArgRules[i].BlockedValues) == 0 {
			return ToolPolicyConfig{}, fmt.Errorf("tool policy arg_rules[%d] (%s) requires allowed_values or blocked_values", i, field)
		}
		for _, v := range value.ArgRules[i].AllowedValues {
			if !isValidScalar(v) {
				return ToolPolicyConfig{}, fmt.Errorf("tool policy arg_rules[%d] (%s) allowed_values must contain only typed scalars", i, field)
			}
		}
		for _, v := range value.ArgRules[i].BlockedValues {
			if !isValidScalar(v) {
				return ToolPolicyConfig{}, fmt.Errorf("tool policy arg_rules[%d] (%s) blocked_values must contain only typed scalars", i, field)
			}
		}
	}
	if (value.MaxAmount == nil && len(value.BlockedEnvs) == 0 && len(value.ArgRules) == 0) ||
		(value.MaxAmount != nil && (math.IsNaN(*value.MaxAmount) || math.IsInf(*value.MaxAmount, 0) || *value.MaxAmount < 0)) ||
		strings.TrimSpace(value.FallbackMessage) == "" {
		return ToolPolicyConfig{}, errors.New("tool policy requires a non-negative max_amount, blocked_envs, or arg_rules, and a fallback_message")
	}
	return value, nil
}

func (f FlagEval) AgentGuardrails() (AgentGuardrailsConfig, error) {
	var value struct {
		MaxActionsPerRun *int `json:"max_actions_per_run"`
	}
	if err := f.decodeConfig(&value); err != nil {
		return AgentGuardrailsConfig{}, fmt.Errorf("agent guardrails: %w", err)
	}
	if value.MaxActionsPerRun == nil || *value.MaxActionsPerRun < 0 {
		return AgentGuardrailsConfig{}, errors.New("agent guardrails require a non-negative max_actions_per_run")
	}
	return AgentGuardrailsConfig{MaxActionsPerRun: *value.MaxActionsPerRun}, nil
}

func (f FlagEval) decodeConfig(out any) error {
	raw := f.StringValue
	if raw == "" {
		raw = flagEval(f.Enabled, f.Value).StringValue
	}
	if !strings.HasPrefix(strings.TrimSpace(raw), "{") {
		return errors.New("expected a JSON object")
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(out); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return errors.New("unexpected trailing JSON content")
	}
	return nil
}

func scalarRat(v any) (*big.Rat, bool) {
	switch n := v.(type) {
	case json.Number:
		s := n.String()
		if strings.ContainsAny(s, "/xXpPbBoO_") {
			return nil, false
		}
		f, err := n.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, false
		}
		r, ok := new(big.Rat).SetString(s)
		return r, ok
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return nil, false
		}
		r, ok := new(big.Rat).SetString(strconv.FormatFloat(n, 'g', -1, 64))
		return r, ok
	case float32:
		f := float64(n)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, false
		}
		r, ok := new(big.Rat).SetString(strconv.FormatFloat(f, 'g', -1, 32))
		return r, ok
	case int:
		return new(big.Rat).SetInt64(int64(n)), true
	case int8:
		return new(big.Rat).SetInt64(int64(n)), true
	case int16:
		return new(big.Rat).SetInt64(int64(n)), true
	case int32:
		return new(big.Rat).SetInt64(int64(n)), true
	case int64:
		return new(big.Rat).SetInt64(n), true
	case uint:
		return new(big.Rat).SetUint64(uint64(n)), true
	case uint8:
		return new(big.Rat).SetUint64(uint64(n)), true
	case uint16:
		return new(big.Rat).SetUint64(uint64(n)), true
	case uint32:
		return new(big.Rat).SetUint64(uint64(n)), true
	case uint64:
		return new(big.Rat).SetUint64(n), true
	default:
		return nil, false
	}
}

func isValidScalar(v any) bool {
	switch v.(type) {
	case string, bool:
		return true
	default:
		_, ok := scalarRat(v)
		return ok
	}
}

func scalarEqual(a, b any) bool {
	switch av := a.(type) {
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	default:
		ar, okA := scalarRat(a)
		if !okA {
			return false
		}
		br, okB := scalarRat(b)
		return okB && ar.Cmp(br) == 0
	}
}

const (
	AutoApproveFlag       = "policy_auto_approve"
	SetEnvironmentDefault = "set_environment_default"
	UpsertSegmentOverride = "upsert_segment_override"
	RemoveSegmentOverride = "remove_segment_override"
)

type PolicyOp struct {
	Type         string          `json:"type"`
	FeatureName  string          `json:"feature_name"`
	SegmentName  string          `json:"segment_name,omitempty"`
	Priority     int             `json:"priority"`
	Enabled      bool            `json:"enabled"`
	RemoteConfig json.RawMessage `json:"remote_config,omitempty"`
}

type PolicyProposal struct {
	Summary   string     `json:"summary"`
	Rationale string     `json:"rationale"`
	Ops       []PolicyOp `json:"ops"`
}

func ValidateOp(op PolicyOp) error {
	if strings.TrimSpace(op.FeatureName) == "" {
		return errors.New("feature_name is required")
	}
	if strings.TrimSpace(op.FeatureName) == AutoApproveFlag {
		return errors.New("policy_auto_approve is operator-managed and cannot be modified by policy operations")
	}
	switch op.Type {
	case SetEnvironmentDefault:
		if op.SegmentName != "" {
			return errors.New("environment defaults cannot specify a segment")
		}
	case UpsertSegmentOverride, RemoveSegmentOverride:
		if op.Type == UpsertSegmentOverride && strings.TrimSpace(op.FeatureName) == transferTool {
			return errors.New("tool_transfer_funds is a global kill switch and cannot have segment overrides")
		}
		if strings.TrimSpace(op.SegmentName) == "" {
			return errors.New("segment_name is required")
		}
		if op.Type == UpsertSegmentOverride && op.Priority < 0 {
			return errors.New("segment priority must be non-negative")
		}
	default:
		return fmt.Errorf("unknown policy operation %q", op.Type)
	}
	if len(op.RemoteConfig) > 0 && !json.Valid(op.RemoteConfig) {
		return errors.New("remote_config must be valid JSON")
	}
	return nil
}

type SegmentSummary struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type FeatureOverride struct {
	FeatureName string `json:"feature_name"`
	SegmentName string `json:"segment_name"`
	Priority    int    `json:"priority"`
	FlagEval
}

type EnvironmentSummary struct {
	ProjectID     int                 `json:"project_id"`
	EnvironmentID int                 `json:"environment_id"`
	UpdatedAt     string              `json:"updated_at"`
	Flags         map[string]FlagEval `json:"flags"`
	Segments      []SegmentSummary    `json:"segments"`
	Overrides     []FeatureOverride   `json:"overrides"`
}

func (d *EnvironmentDocument) Summary() *EnvironmentSummary {
	s := &EnvironmentSummary{
		ProjectID: d.Project.ID, EnvironmentID: d.ID, UpdatedAt: d.UpdatedAt,
		Flags:     make(map[string]FlagEval, len(d.FeatureStates)),
		Segments:  make([]SegmentSummary, 0, len(d.Project.Segments)),
		Overrides: []FeatureOverride{},
	}
	for _, state := range d.FeatureStates {
		s.Flags[state.Feature.Name] = flagEval(state.Enabled, state.Value)
	}
	for _, segment := range d.Project.Segments {
		s.Segments = append(s.Segments, SegmentSummary{ID: segment.ID, Name: segment.Name})
		for _, state := range segment.FeatureStates {
			override := FeatureOverride{
				FeatureName: state.Feature.Name, SegmentName: segment.Name,
				FlagEval: flagEval(state.Enabled, state.Value),
			}
			if state.FeatureSegment != nil {
				override.Priority = state.FeatureSegment.Priority
			}
			s.Overrides = append(s.Overrides, override)
		}
	}
	return s
}

func parseEnvironmentDocument(raw []byte) (*EnvironmentDocument, error) {
	var doc EnvironmentDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("decode environment document: %w", err)
	}
	if doc.ID <= 0 || doc.Project.ID <= 0 || doc.APIKey == "" {
		return nil, errors.New("environment document is missing its ID, project ID, or API key")
	}
	doc.Raw = bytes.Clone(raw)
	return &doc, nil
}
