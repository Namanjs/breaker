package flagsmith

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

func ValidateProposalOps(doc *EnvironmentDocument, ops []PolicyOp) error {
	if len(ops) == 0 {
		return errors.New("at least one policy operation is required")
	}
	if doc == nil {
		return errors.New("environment document is required")
	}
	for i, op := range ops {
		if err := ValidateOp(op); err != nil {
			return fmt.Errorf("operation %d: %w", i+1, err)
		}
		if findFeatureState(doc.FeatureStates, op.FeatureName) < 0 {
			return fmt.Errorf("operation %d: unknown feature %q", i+1, op.FeatureName)
		}
		if op.Type != SetEnvironmentDefault && findSegment(doc.Project.Segments, op.SegmentName) < 0 {
			return fmt.Errorf("operation %d: unknown segment %q", i+1, op.SegmentName)
		}
	}
	return nil
}

func findFeatureState(states []FeatureState, name string) int {
	return slices.IndexFunc(states, func(state FeatureState) bool { return state.Feature.Name == name })
}

func findSegment(segments []Segment, name string) int {
	return slices.IndexFunc(segments, func(segment Segment) bool { return segment.Name == name })
}

func RemoteConfigString(raw json.RawMessage) (*string, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}

	var value string
	if raw[0] == '"' {
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, err
		}
	} else {
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			return nil, err
		}
		value = compact.String()
	}
	return &value, nil
}

func PatchEnvironmentDocument(rawDoc []byte, ops []PolicyOp) ([]byte, error) {
	doc, err := parseEnvironmentDocument(rawDoc)
	if err != nil {
		return nil, err
	}
	return patchEnvironmentDocument(doc, ops)
}

func patchEnvironmentDocument(doc *EnvironmentDocument, ops []PolicyOp) ([]byte, error) {
	if err := ValidateProposalOps(doc, ops); err != nil {
		return nil, err
	}

	// The typed document validates the shape. Keep the original fields and
	// number precision in the copy passed to the SDK.
	var raw map[string]any
	decoder := json.NewDecoder(bytes.NewReader(doc.Raw))
	decoder.UseNumber()
	if err := decoder.Decode(&raw); err != nil {
		return nil, fmt.Errorf("copy environment document: %w", err)
	}

	defaults, _ := raw["feature_states"].([]any)
	project, _ := raw["project"].(map[string]any)
	segments, _ := project["segments"].([]any)
	for _, op := range ops {
		baseIndex := findRawFeatureState(defaults, op.FeatureName)
		if baseIndex < 0 {
			return nil, fmt.Errorf("environment JSON is missing a state for %q", op.FeatureName)
		}
		base := defaults[baseIndex].(map[string]any)
		if op.Type == SetEnvironmentDefault {
			if err := setPatchedState(base, op); err != nil {
				return nil, err
			}
			continue
		}

		segmentIndex := slices.IndexFunc(segments, func(entry any) bool {
			segment, _ := entry.(map[string]any)
			return segment["name"] == op.SegmentName
		})
		if segmentIndex < 0 {
			return nil, fmt.Errorf("environment JSON is missing segment %q", op.SegmentName)
		}
		segment := segments[segmentIndex].(map[string]any)
		states, _ := segment["feature_states"].([]any)
		index := findRawFeatureState(states, op.FeatureName)

		if op.Type == RemoveSegmentOverride {
			if index >= 0 {
				segment["feature_states"] = slices.Delete(states, index, index+1)
			}
			continue
		}

		var state map[string]any
		if index < 0 {
			// A new override has no live state ID. The SDK accepts absent
			// django_id and featurestate_uuid and matches on the feature ID.
			state = map[string]any{"feature": base["feature"]}
			segment["feature_states"] = append(states, state)
		} else {
			state = states[index].(map[string]any)
		}
		priority, _ := state["feature_segment"].(map[string]any)
		if priority == nil {
			priority = make(map[string]any)
			state["feature_segment"] = priority
		}
		priority["priority"] = op.Priority
		if err := setPatchedState(state, op); err != nil {
			return nil, err
		}
	}
	return json.Marshal(raw)
}

func findRawFeatureState(states []any, name string) int {
	return slices.IndexFunc(states, func(entry any) bool {
		state, _ := entry.(map[string]any)
		feature, _ := state["feature"].(map[string]any)
		return feature["name"] == name
	})
}

func setPatchedState(state map[string]any, op PolicyOp) error {
	value, err := RemoteConfigString(op.RemoteConfig)
	if err != nil {
		return err
	}
	state["enabled"] = op.Enabled
	if op.FeatureName != ExperimentTransferFlag || value != nil {
		state["feature_state_value"] = value
	}
	return nil
}

// ValidatePolicyConfigs checks the configuration of proposed writes. Reverts
// use the original snapshot, which may contain older policy values.
func ValidatePolicyConfigs(ops []PolicyOp) error {
	for i, op := range ops {
		if op.Type == RemoveSegmentOverride {
			continue
		}
		if !strings.HasPrefix(op.FeatureName, "policy_") && op.FeatureName != "agent_guardrails" {
			continue
		}
		value, err := RemoteConfigString(op.RemoteConfig)
		if err == nil {
			if value == nil {
				return fmt.Errorf("operation %d: %s requires remote_config", i+1, op.FeatureName)
			}
			flag := FlagEval{StringValue: *value}
			if strings.HasPrefix(op.FeatureName, "policy_") {
				_, err = flag.ToolPolicy()
			} else {
				_, err = flag.AgentGuardrails()
			}
		}
		if err != nil {
			return fmt.Errorf("operation %d: %w", i+1, err)
		}
	}
	return nil
}
