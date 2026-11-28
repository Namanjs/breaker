package flagsmith

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/Namanjs/breaker/internal/db"
)

// BaselineRevisionHash computes a deterministic SHA-256 fingerprint of the
// normalized Flagsmith summary so any policy state or revision change alters
// the hash.
func BaselineRevisionHash(doc *EnvironmentDocument) string {
	if doc == nil {
		return ""
	}
	summary := doc.Summary()
	segments := slices.Clone(summary.Segments)
	slices.SortStableFunc(segments, func(a, b SegmentSummary) int {
		return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Name, b.Name))
	})
	overrides := slices.Clone(summary.Overrides)
	slices.SortStableFunc(overrides, func(a, b FeatureOverride) int {
		return cmp.Or(cmp.Compare(a.FeatureName, b.FeatureName), cmp.Compare(a.SegmentName, b.SegmentName), cmp.Compare(a.Priority, b.Priority))
	})

	payload := struct {
		ProjectID     int                 `json:"project_id"`
		EnvironmentID int                 `json:"environment_id"`
		UpdatedAt     string              `json:"updated_at"`
		Flags         map[string]FlagEval `json:"flags"`
		Segments      []SegmentSummary    `json:"segments"`
		Overrides     []FeatureOverride   `json:"overrides"`
	}{
		ProjectID:     summary.ProjectID,
		EnvironmentID: summary.EnvironmentID,
		UpdatedAt:     summary.UpdatedAt,
		Flags:         summary.Flags,
		Segments:      segments,
		Overrides:     overrides,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// PolicyStateFingerprint computes a timestamp-free SHA-256 fingerprint over all
// evaluation-relevant policy state in doc (flags, values, multivariate
// allocations, segments, segment rules, segment overrides, priorities, and
// identity overrides). Used for reconciliation where updated_at changes on publish.
func PolicyStateFingerprint(doc *EnvironmentDocument) string {
	if doc == nil {
		return ""
	}
	type canonicalMultivariate struct {
		ID                   int             `json:"id,omitempty"`
		MVFSValueUUID        string          `json:"mv_fs_value_uuid,omitempty"`
		OptionID             int             `json:"option_id,omitempty"`
		PercentageAllocation float64         `json:"percentage_allocation"`
		OptionValue          json.RawMessage `json:"option_value"`
	}
	type canonicalFeatureState struct {
		FeatureName        string                  `json:"feature_name"`
		Enabled            bool                    `json:"enabled"`
		Priority           int                     `json:"priority,omitempty"`
		Value              json.RawMessage         `json:"value"`
		BucketDjangoID     int                     `json:"bucket_django_id,omitempty"`
		BucketStateUUID    string                  `json:"bucket_state_uuid,omitempty"`
		MultivariateValues []canonicalMultivariate `json:"multivariate_values,omitempty"`
	}
	type canonicalSegment struct {
		ID            int                     `json:"id"`
		Name          string                  `json:"name"`
		Rules         json.RawMessage         `json:"rules"`
		FeatureStates []canonicalFeatureState `json:"feature_states"`
	}
	type canonicalIdentityOverride struct {
		Identifier       string                  `json:"identifier"`
		IdentityFeatures []canonicalFeatureState `json:"identity_features"`
	}

	normState := func(fs FeatureState, includePriority bool) canonicalFeatureState {
		priority := 0
		if includePriority {
			priority = statePriority(fs)
		}
		var mv []canonicalMultivariate
		var bucketDjangoID int
		var bucketStateUUID string
		if len(fs.MultivariateFeatureStateValues) > 0 {
			bucketDjangoID = fs.DjangoID
			bucketStateUUID = fs.FeatureStateUUID
			mv = make([]canonicalMultivariate, 0, len(fs.MultivariateFeatureStateValues))
			for _, item := range fs.MultivariateFeatureStateValues {
				var optID int
				var optVal any
				if item.MultivariateFeatureOption != nil {
					optID = item.MultivariateFeatureOption.ID
					optVal = item.MultivariateFeatureOption.Value
				}
				mv = append(mv, canonicalMultivariate{
					ID:                   item.ID,
					MVFSValueUUID:        item.MVFSValueUUID,
					OptionID:             optID,
					PercentageAllocation: item.PercentageAllocation,
					OptionValue:          canonicalFlagValue(optVal),
				})
			}
			slices.SortStableFunc(mv, func(a, b canonicalMultivariate) int {
				return cmp.Or(
					cmp.Compare(a.ID, b.ID),
					cmp.Compare(a.MVFSValueUUID, b.MVFSValueUUID),
					cmp.Compare(a.OptionID, b.OptionID),
					bytes.Compare(a.OptionValue, b.OptionValue),
					cmp.Compare(a.PercentageAllocation, b.PercentageAllocation),
				)
			})
		}
		return canonicalFeatureState{
			FeatureName:        fs.Feature.Name,
			Enabled:            fs.Enabled,
			Priority:           priority,
			Value:              canonicalFlagValue(fs.Value),
			BucketDjangoID:     bucketDjangoID,
			BucketStateUUID:    bucketStateUUID,
			MultivariateValues: mv,
		}
	}

	envStates := make([]canonicalFeatureState, 0, len(doc.FeatureStates))
	for _, fs := range doc.FeatureStates {
		envStates = append(envStates, normState(fs, false))
	}
	slices.SortStableFunc(envStates, func(a, b canonicalFeatureState) int {
		return cmp.Compare(a.FeatureName, b.FeatureName)
	})

	segments := make([]canonicalSegment, 0, len(doc.Project.Segments))
	for _, seg := range doc.Project.Segments {
		segStates := make([]canonicalFeatureState, 0, len(seg.FeatureStates))
		for _, fs := range seg.FeatureStates {
			segStates = append(segStates, normState(fs, true))
		}
		slices.SortStableFunc(segStates, func(a, b canonicalFeatureState) int {
			return cmp.Or(cmp.Compare(a.FeatureName, b.FeatureName), cmp.Compare(a.Priority, b.Priority))
		})
		segments = append(segments, canonicalSegment{
			ID:            seg.ID,
			Name:          seg.Name,
			Rules:         canonicalRawJSONOrNull(seg.Rules),
			FeatureStates: segStates,
		})
	}
	slices.SortStableFunc(segments, func(a, b canonicalSegment) int {
		return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Name, b.Name))
	})

	identityOverrides := make([]canonicalIdentityOverride, 0, len(doc.IdentityOverrides))
	for _, idOv := range doc.IdentityOverrides {
		idStates := make([]canonicalFeatureState, 0, len(idOv.IdentityFeatures))
		for _, fs := range idOv.IdentityFeatures {
			idStates = append(idStates, normState(fs, false))
		}
		slices.SortStableFunc(idStates, func(a, b canonicalFeatureState) int {
			return cmp.Compare(a.FeatureName, b.FeatureName)
		})
		identityOverrides = append(identityOverrides, canonicalIdentityOverride{
			Identifier:       idOv.Identifier,
			IdentityFeatures: idStates,
		})
	}
	slices.SortStableFunc(identityOverrides, func(a, b canonicalIdentityOverride) int {
		return cmp.Compare(a.Identifier, b.Identifier)
	})

	payload := struct {
		ProjectID         int                         `json:"project_id"`
		EnvironmentID     int                         `json:"environment_id"`
		FeatureStates     []canonicalFeatureState     `json:"feature_states"`
		Segments          []canonicalSegment          `json:"segments"`
		IdentityOverrides []canonicalIdentityOverride `json:"identity_overrides"`
	}{
		ProjectID:         doc.Project.ID,
		EnvironmentID:     doc.ID,
		FeatureStates:     envStates,
		Segments:          segments,
		IdentityOverrides: identityOverrides,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// PolicyStateFingerprintFromRaw parses a raw Flagsmith environment document and
// returns its timestamp-free PolicyStateFingerprint.
func PolicyStateFingerprintFromRaw(raw []byte) (string, error) {
	doc, err := parseEnvironmentDocument(raw)
	if err != nil {
		return "", err
	}
	return PolicyStateFingerprint(doc), nil
}

func canonicalFlagValue(value any) json.RawMessage {
	if value == nil {
		return json.RawMessage("null")
	}
	if str, ok := value.(string); ok {
		trimmed := bytes.TrimSpace([]byte(str))
		if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') && json.Valid(trimmed) {
			if norm := canonicalRawJSON(trimmed); norm != nil {
				out, _ := json.Marshal(string(norm))
				return out
			}
		}
		out, _ := json.Marshal(str)
		return out
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage("null")
	}
	return canonicalRawJSONOrNull(raw)
}

// TraceFingerprint computes a deterministic SHA-256 fingerprint over the
// ordered runs and calls included in dry-run replay.
func TraceFingerprint(runs []db.RunWithCalls) string {
	type canonicalCall struct {
		ID             int64           `json:"id"`
		StepIndex      int             `json:"step_index"`
		ToolName       string          `json:"tool_name"`
		Decision       string          `json:"decision"`
		DependencyKind string          `json:"dependency_kind"`
		DependsOnStep  *int            `json:"depends_on_step,omitempty"`
		Arguments      json.RawMessage `json:"arguments"`
		ResolvedTraits json.RawMessage `json:"resolved_traits"`
	}
	type canonicalRun struct {
		RunID    string          `json:"run_id"`
		Source   string          `json:"source"`
		AgentID  string          `json:"agent_id"`
		Env      string          `json:"env"`
		Tier     string          `json:"tier"`
		TaskID   string          `json:"task_id"`
		RecordID string          `json:"record_id"`
		Calls    []canonicalCall `json:"calls"`
	}

	ordered := slices.Clone(runs)
	slices.SortStableFunc(ordered, func(a, b db.RunWithCalls) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.RunID, b.RunID))
	})

	entries := make([]canonicalRun, 0, len(ordered))
	for _, run := range ordered {
		if len(run.Calls) == 0 {
			continue
		}
		calls := slices.Clone(run.Calls)
		slices.SortStableFunc(calls, func(a, b db.ToolCall) int {
			return cmp.Or(cmp.Compare(a.StepIndex, b.StepIndex), cmp.Compare(a.ID, b.ID))
		})
		normCalls := make([]canonicalCall, 0, len(calls))
		for _, call := range calls {
			depKind := call.DependencyKind
			if depKind == "" {
				depKind = "unknown"
			}
			normCalls = append(normCalls, canonicalCall{
				ID:             call.ID,
				StepIndex:      call.StepIndex,
				ToolName:       call.ToolName,
				Decision:       call.Decision,
				DependencyKind: depKind,
				DependsOnStep:  call.DependsOnStep,
				Arguments:      canonicalRawJSONOrNull(call.ArgumentsJSON),
				ResolvedTraits: canonicalRawJSONOrNull(call.ResolvedTraitsJSON),
			})
		}
		entries = append(entries, canonicalRun{
			RunID:    run.RunID,
			Source:   run.Source,
			AgentID:  run.AgentID,
			Env:      run.Env,
			Tier:     run.Tier,
			TaskID:   run.TaskID,
			RecordID: run.RecordID,
			Calls:    normCalls,
		})
	}

	raw, _ := json.Marshal(entries)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ReviewReportHash computes a deterministic SHA-256 hash over the baseline
// revision, trace fingerprint, canonical policy operations, and dry-run report.
func ReviewReportHash(baselineRev, traceFP string, ops []PolicyOp, report *DryRunReport) (string, error) {
	if report == nil {
		return "", errors.New("dry-run report is required")
	}
	canonicalOps := make([]PolicyOp, len(ops))
	for i, op := range ops {
		op.RemoteConfig = canonicalRawJSON(op.RemoteConfig)
		canonicalOps[i] = op
	}
	reportCopy := *report
	if reportCopy.Items == nil {
		reportCopy.Items = []DryRunItem{}
	}
	payload := struct {
		BaselineEnvRevision string        `json:"baseline_env_revision"`
		TraceFingerprint    string        `json:"trace_fingerprint"`
		Ops                 []PolicyOp    `json:"ops"`
		Report              *DryRunReport `json:"report"`
	}{
		BaselineEnvRevision: baselineRev,
		TraceFingerprint:    traceFP,
		Ops:                 canonicalOps,
		Report:              &reportCopy,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("encode review report hash payload: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func canonicalRawJSON(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return bytes.Clone(trimmed)
	}
	out, err := json.Marshal(value)
	if err != nil {
		return bytes.Clone(trimmed)
	}
	return out
}

func canonicalRawJSONOrNull(raw json.RawMessage) json.RawMessage {
	if norm := canonicalRawJSON(raw); norm != nil {
		return norm
	}
	return json.RawMessage("null")
}
