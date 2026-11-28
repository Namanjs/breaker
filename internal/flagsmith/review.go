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
	variants := make([]ExperimentVariantSummary, len(summary.ExperimentVariants))
	for i, variant := range summary.ExperimentVariants {
		variant.RawConfig = canonicalRawJSON(variant.RawConfig)
		variants[i] = variant
	}
	slices.SortStableFunc(variants, func(a, b ExperimentVariantSummary) int {
		return cmp.Compare(a.VariantName, b.VariantName)
	})

	payload := struct {
		ProjectID          int                        `json:"project_id"`
		EnvironmentID      int                        `json:"environment_id"`
		UpdatedAt          string                     `json:"updated_at"`
		Flags              map[string]FlagEval        `json:"flags"`
		Segments           []SegmentSummary           `json:"segments"`
		Overrides          []FeatureOverride          `json:"overrides"`
		ExperimentVariants []ExperimentVariantSummary `json:"experiment_variants"`
	}{
		ProjectID:          summary.ProjectID,
		EnvironmentID:      summary.EnvironmentID,
		UpdatedAt:          summary.UpdatedAt,
		Flags:              summary.Flags,
		Segments:           segments,
		Overrides:          overrides,
		ExperimentVariants: variants,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// TraceFingerprint computes a deterministic SHA-256 fingerprint over the
// ordered non-experiment runs and calls included in dry-run replay.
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
		if run.Source == "experiment" {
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
