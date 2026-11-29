package flagsmith

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"
)

var ErrBaselineDrifted = errors.New("Flagsmith baseline environment drifted since review")

var ErrRevertDrifted = errors.New("Flagsmith target changed after deployment")

type ApplyResult struct {
	BeforeOps       []PolicyOp          `json:"before_ops"`
	Summary         *EnvironmentSummary `json:"summary"`
	Synced          bool                `json:"synced"`
	DeployedEnvJSON json.RawMessage     `json:"-"`
	PolicyRevision  string              `json:"-"`
}

type policyTarget struct {
	feature string
	segment string
}

func (t policyTarget) state(doc *EnvironmentDocument) (FeatureState, bool) {
	states := doc.FeatureStates
	if t.segment != "" {
		index := findSegment(doc.Project.Segments, t.segment)
		if index < 0 {
			return FeatureState{}, false
		}
		states = doc.Project.Segments[index].FeatureStates
	}
	if index := findFeatureState(states, t.feature); index >= 0 {
		return states[index], true
	}
	return FeatureState{}, false
}

func statePriority(state FeatureState) int {
	if state.FeatureSegment != nil {
		return state.FeatureSegment.Priority
	}
	return 0
}

func CaptureBeforeSnapshot(doc *EnvironmentDocument, ops []PolicyOp) ([]PolicyOp, error) {
	if err := ValidateProposalOps(doc, ops); err != nil {
		return nil, err
	}
	before := make([]PolicyOp, 0, len(ops))
	seen := make(map[policyTarget]bool)
	for _, op := range ops {
		target := policyTarget{op.FeatureName, op.SegmentName}
		if seen[target] {
			continue
		}

		reverse := PolicyOp{Type: op.Type, FeatureName: op.FeatureName, SegmentName: op.SegmentName}
		if state, exists := target.state(doc); exists {
			if op.SegmentName != "" {
				reverse.Type = UpsertSegmentOverride
				reverse.Priority = statePriority(state)
			}
			reverse.Enabled = state.Enabled
			if state.Value != nil {
				raw, err := json.Marshal(state.Value)
				if err != nil {
					return nil, fmt.Errorf("capture value for %q: %w", op.FeatureName, err)
				}
				reverse.RemoteConfig = raw
			}
		} else {
			if op.Type == RemoveSegmentOverride {
				continue
			}
			reverse.Type = RemoveSegmentOverride
		}
		before = append(before, reverse)
		seen[target] = true
	}
	return before, nil
}

func (m *ManagementClient) ApplyOps(ctx context.Context, ops []PolicyOp) (*ApplyResult, error) {
	return m.ApplyOpsWithBaselineCheck(ctx, ops, "")
}

func (m *ManagementClient) ApplyOpsWithBaselineCheck(ctx context.Context, ops []PolicyOp, expectedBaselineRev string) (*ApplyResult, error) {
	_, doc, err := m.edge.FetchEnvironmentDocument(ctx)
	if err != nil {
		return nil, fmt.Errorf("fetch live environment: %w", err)
	}
	if expectedBaselineRev != "" {
		if actual := BaselineRevisionHash(doc); actual != expectedBaselineRev {
			return nil, fmt.Errorf("%w: expected %s, got %s", ErrBaselineDrifted, expectedBaselineRev, actual)
		}
	}
	before, err := CaptureBeforeSnapshot(doc, ops)
	if err != nil {
		return nil, err
	}
	return m.applyOps(ctx, doc, ops, before)
}

func (m *ManagementClient) RevertOps(ctx context.Context, beforeOps []PolicyOp) (*ApplyResult, error) {
	if len(beforeOps) > 0 {
		return m.ApplyOps(ctx, beforeOps)
	}
	_, doc, err := m.edge.FetchEnvironmentDocument(ctx)
	if err != nil {
		return nil, fmt.Errorf("fetch live environment: %w", err)
	}
	return &ApplyResult{BeforeOps: []PolicyOp{}, Summary: doc.Summary(), Synced: true}, nil
}

// RevertReviewedOps compares the deployed targets with live state before restoring them.
func (m *ManagementClient) RevertReviewedOps(ctx context.Context, ops, beforeOps []PolicyOp, deployedRaw []byte) (*ApplyResult, error) {
	if len(deployedRaw) == 0 {
		return nil, fmt.Errorf("%w: deployment has no saved Flagsmith state", ErrRevertDrifted)
	}
	deployed, err := parseEnvironmentDocument(deployedRaw)
	if err != nil {
		return nil, err
	}
	_, live, err := m.edge.FetchEnvironmentDocument(ctx)
	if err != nil {
		return nil, err
	}
	if deployed.ID != live.ID || deployed.Project.ID != live.Project.ID {
		return nil, ErrRevertDrifted
	}
	for _, op := range ops {
		target := policyTarget{op.FeatureName, op.SegmentName}
		want, wantExists := target.state(deployed)
		current, exists := target.state(live)
		if exists != wantExists || (exists && (current.Feature.ID != want.Feature.ID ||
			!reflect.DeepEqual(normalizeFeatureState(current, op.SegmentName != ""), normalizeFeatureState(want, op.SegmentName != "")))) {
			return nil, fmt.Errorf("%w: %s (segment %q)", ErrRevertDrifted, op.FeatureName, op.SegmentName)
		}
		if op.SegmentName != "" {
			depIdx := findSegment(deployed.Project.Segments, op.SegmentName)
			liveIdx := findSegment(live.Project.Segments, op.SegmentName)
			if depIdx < 0 || liveIdx < 0 ||
				!bytes.Equal(canonicalRawJSONOrNull(deployed.Project.Segments[depIdx].Rules), canonicalRawJSONOrNull(live.Project.Segments[liveIdx].Rules)) {
				return nil, fmt.Errorf("%w: segment %q rules changed", ErrRevertDrifted, op.SegmentName)
			}
		}
	}
	if len(beforeOps) == 0 {
		return &ApplyResult{BeforeOps: []PolicyOp{}, Summary: live.Summary(), Synced: true}, nil
	}
	undo, err := CaptureBeforeSnapshot(live, beforeOps)
	if err != nil {
		return nil, err
	}
	return m.applyOps(ctx, live, beforeOps, undo)
}

func (m *ManagementClient) applyOps(ctx context.Context, doc *EnvironmentDocument, ops, before []PolicyOp) (*ApplyResult, error) {
	type expectedState struct {
		op    PolicyOp
		value *string
	}
	expected := make(map[policyTarget]expectedState)
	result := &ApplyResult{BeforeOps: before, Summary: doc.Summary()}

	for i, op := range ops {
		value, err := RemoteConfigString(op.RemoteConfig)
		if err != nil {
			return result, err
		}
		switch op.Type {
		case SetEnvironmentDefault:
			_, err = m.EnsureFeature(ctx, doc.Project.ID, doc.APIKey, op.FeatureName, op.Enabled, value)
		case UpsertSegmentOverride, RemoveSegmentOverride:
			featureID := doc.FeatureStates[findFeatureState(doc.FeatureStates, op.FeatureName)].Feature.ID
			segmentID := doc.Project.Segments[findSegment(doc.Project.Segments, op.SegmentName)].ID
			if op.Type == UpsertSegmentOverride {
				err = m.UpsertSegmentOverride(ctx, doc.Project.ID, doc.ID, doc.APIKey, featureID, segmentID, op.Priority, op.Enabled, value)
			} else {
				err = m.RemoveSegmentOverride(ctx, doc.ID, featureID, segmentID)
			}
		}
		if err != nil {
			// Keep the snapshot available to undo writes that may have succeeded.
			return result, fmt.Errorf("apply operation %d (%s on %s): %w", i+1, op.Type, op.FeatureName, err)
		}
		expected[policyTarget{op.FeatureName, op.SegmentName}] = expectedState{op, value}
	}

	raw, latest, err := m.edge.waitForDocument(ctx, 8*time.Second, func(doc *EnvironmentDocument) bool {
		for target, want := range expected {
			state, exists := target.state(doc)
			if want.op.Type == RemoveSegmentOverride {
				if exists {
					return false
				}
				continue
			}
			if !exists || !matchesFlag(flagEval(state.Enabled, state.Value), want.op.Enabled, want.value) ||
				(want.op.Type == UpsertSegmentOverride && statePriority(state) != want.op.Priority) {
				return false
			}
		}
		return true
	})
	if latest != nil {
		result.Summary = latest.Summary()
	}
	if err == nil {
		result.DeployedEnvJSON = raw
		result.PolicyRevision = BaselineRevisionHash(latest)
	}
	result.Synced = err == nil
	return result, err
}
