package flagsmith

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/seed"
)

func TestBaselineRevisionHashDeterminismAndSensitivity(t *testing.T) {
	raw := readFixture(t)
	doc, err := parseEnvironmentDocument(raw)
	requireOK(t, err)

	h1 := BaselineRevisionHash(doc)
	if len(h1) != 64 {
		t.Fatalf("expected 64-char sha256 hex, got %q", h1)
	}
	// Reordering slices in doc should produce the same hash.
	reordered := *doc
	reordered.FeatureStates = slices.Clone(doc.FeatureStates)
	slices.Reverse(reordered.FeatureStates)
	reordered.Project.Segments = slices.Clone(doc.Project.Segments)
	slices.Reverse(reordered.Project.Segments)
	if h2 := BaselineRevisionHash(&reordered); h2 != h1 {
		t.Fatalf("BaselineRevisionHash changed when input slices were reordered: %s vs %s", h1, h2)
	}

	// A timestamp-only refresh leaves the policy revision unchanged.
	updatedDoc := *doc
	updatedDoc.UpdatedAt = "2026-11-26T00:00:00Z"
	if hUpdated := BaselineRevisionHash(&updatedDoc); hUpdated != h1 {
		t.Fatal("BaselineRevisionHash changed when only UpdatedAt changed")
	}

	// Segment rules affect policy even without a new provider timestamp.
	rulesChanged, err := parseEnvironmentDocument(raw)
	requireOK(t, err)
	rulesChanged.Project.Segments[0].Rules = json.RawMessage(`[{"type":"ALL","conditions":[{"operator":"EQUAL","property":"account_tier","value":"another-tier"}]}]`)
	if BaselineRevisionHash(rulesChanged) == h1 {
		t.Fatal("BaselineRevisionHash did not change when segment rules changed")
	}

	// Mutating a flag/override changes the hash even if UpdatedAt is unchanged.
	patchedRaw, err := PatchEnvironmentDocument(raw, []PolicyOp{transferCap(standardSegment, 1, 50)})
	requireOK(t, err)
	patchedDoc, err := parseEnvironmentDocument(patchedRaw)
	requireOK(t, err)
	if hPatched := BaselineRevisionHash(patchedDoc); hPatched == h1 {
		t.Fatal("BaselineRevisionHash did not change after patching policy")
	}
}

func TestTraceFingerprintDeterminismAndSensitivity(t *testing.T) {
	runs, err := seed.HistoricalTrace(time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC))
	requireOK(t, err)
	var id int64
	for i := range runs {
		for j := range runs[i].Calls {
			id++
			runs[i].Calls[j].ID = id
		}
	}

	fp1 := TraceFingerprint(runs)
	if len(fp1) != 64 {
		t.Fatalf("expected 64-char sha256 hex, got %q", fp1)
	}

	// Reordering runs/calls must NOT alter TraceFingerprint.
	shuffled := make([]db.RunWithCalls, len(runs))
	for i, run := range runs {
		run.Calls = slices.Clone(run.Calls)
		slices.Reverse(run.Calls)
		shuffled[i] = run
	}
	slices.Reverse(shuffled)
	if fp2 := TraceFingerprint(shuffled); fp2 != fp1 {
		t.Fatalf("TraceFingerprint changed across ordering: %s vs %s", fp1, fp2)
	}

	// Adding a new live call changes TraceFingerprint.
	withNewCall := slices.Clone(runs)
	withNewCall = append(withNewCall, db.RunWithCalls{
		AgentRun: db.AgentRun{RunID: "live-1", Source: "live", AgentID: "finance-bot", Env: "prod", Tier: "standard"},
		Calls: []db.ToolCall{{
			ID: 999, StepIndex: 1, ToolName: "transfer_funds", Decision: "ALLOWED",
			ArgumentsJSON: json.RawMessage(`{"amount":400}`), ResolvedTraitsJSON: json.RawMessage(`{"account_tier":"standard"}`),
			DependencyKind: "independent",
		}},
	})
	if fpNew := TraceFingerprint(withNewCall); fpNew == fp1 {
		t.Fatal("TraceFingerprint did not change when a new live call was added")
	}

	// Modifying dependency metadata changes TraceFingerprint.
	modifiedDep := slices.Clone(runs)
	modifiedDep[0].Calls = slices.Clone(runs[0].Calls)
	modifiedDep[0].Calls[1].DependencyKind = "independent"
	modifiedDep[0].Calls[1].DependsOnStep = nil
	if fpDep := TraceFingerprint(modifiedDep); fpDep == fp1 {
		t.Fatal("TraceFingerprint did not change when dependency metadata changed")
	}
}

func TestReviewReportHashCanonicalJSON(t *testing.T) {
	raw := readFixture(t)
	runs, err := seed.HistoricalTrace(time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC))
	requireOK(t, err)
	ops := []PolicyOp{{
		Type: UpsertSegmentOverride, FeatureName: transferPolicy, SegmentName: standardSegment,
		Priority: 1, Enabled: true,
		RemoteConfig: json.RawMessage(` { "fallback_message" : "Escalate", "max_amount" : 50 } `),
	}}
	report, err := Simulate(t.Context(), raw, runs, ops)
	requireOK(t, err)

	doc, err := parseEnvironmentDocument(raw)
	requireOK(t, err)
	baseRev := BaselineRevisionHash(doc)
	traceFP := TraceFingerprint(runs)

	h1, err := ReviewReportHash(baseRev, traceFP, ops, report)
	requireOK(t, err)

	// Simulate JSONB round-trip with normalized key order and whitespace.
	opsJSON, err := json.Marshal(ops)
	requireOK(t, err)
	var roundTrippedOps []PolicyOp
	requireOK(t, json.Unmarshal(opsJSON, &roundTrippedOps))
	roundTrippedOps[0].RemoteConfig = json.RawMessage(`{"max_amount":50,"fallback_message":"Escalate"}`)

	h2, err := ReviewReportHash(baseRev, traceFP, roundTrippedOps, report)
	requireOK(t, err)
	if h1 != h2 {
		t.Fatalf("ReviewReportHash was not canonical across JSON key ordering: %s vs %s", h1, h2)
	}
}

func TestApplyOpsWithBaselineCheckAbortsOnDrift(t *testing.T) {
	fake, client := newManagementFixture(t, true)
	ctx := t.Context()
	_, err := client.EnsureBaselineSchema(ctx)
	requireOK(t, err)

	_, doc, err := client.edge.FetchEnvironmentDocument(ctx)
	requireOK(t, err)
	expectedRev := BaselineRevisionHash(doc)

	// Simulate an out-of-band Flagsmith mutation before publish.
	_, err = client.ApplyOps(ctx, []PolicyOp{transferCap(standardSegment, 1, 100)})
	requireOK(t, err)

	fake.mu.Lock()
	writesBefore := fake.writes
	fake.mu.Unlock()

	_, err = client.ApplyOpsWithBaselineCheck(ctx, []PolicyOp{transferCap(standardSegment, 1, 50)}, expectedRev)
	if !errors.Is(err, ErrBaselineDrifted) {
		t.Fatalf("expected ErrBaselineDrifted, got %v", err)
	}

	fake.mu.Lock()
	writesAfter := fake.writes
	fake.mu.Unlock()
	if writesAfter != writesBefore {
		t.Fatalf("ApplyOpsWithBaselineCheck wrote %d times after drift detection, want 0", writesAfter-writesBefore)
	}

	// Re-fetching the new baseline revision succeeds.
	_, currentDoc, err := client.edge.FetchEnvironmentDocument(ctx)
	requireOK(t, err)
	result, err := client.ApplyOpsWithBaselineCheck(ctx, []PolicyOp{transferCap(standardSegment, 1, 50)}, BaselineRevisionHash(currentDoc))
	requireOK(t, err)
	if !result.Synced {
		t.Fatalf("expected synced apply with current revision, got %+v", result)
	}
}

func TestRevertReviewedOpsDetectsMultivariateAndSegmentRuleDrift(t *testing.T) {
	rawBaseline := readFixture(t)
	ops := []PolicyOp{transferCap(standardSegment, 1, 50)}
	deployedRaw, err := PatchEnvironmentDocument(rawBaseline, ops)
	requireOK(t, err)
	deployedDoc, err := parseEnvironmentDocument(deployedRaw)
	requireOK(t, err)
	beforeOps, err := CaptureBeforeSnapshot(deployedDoc, ops)
	requireOK(t, err)

	makeMutatedEdge := func(t *testing.T, mutate func(doc map[string]any)) *EdgeClient {
		t.Helper()
		var doc map[string]any
		requireOK(t, json.Unmarshal(deployedRaw, &doc))
		mutate(doc)
		mutated, err := json.Marshal(doc)
		requireOK(t, err)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(mutated)
		}))
		t.Cleanup(srv.Close)
		return NewEdgeClient(srv.URL, "fixture-server")
	}

	t.Run("rejects revert when multivariate allocations added to target override", func(t *testing.T) {
		edge := makeMutatedEdge(t, func(doc map[string]any) {
			project := doc["project"].(map[string]any)
			for _, segAny := range project["segments"].([]any) {
				seg := segAny.(map[string]any)
				if seg["name"] == standardSegment {
					for _, fsAny := range seg["feature_states"].([]any) {
						fs := fsAny.(map[string]any)
						feat := fs["feature"].(map[string]any)
						if feat["name"] == transferPolicy {
							fs["multivariate_feature_state_values"] = []map[string]any{
								{"id": 10, "percentage_allocation": 50, "multivariate_feature_option": map[string]any{"id": 100, "value": "variant-a"}},
							}
						}
					}
				}
			}
		})
		mgmt := NewManagementClient("http://127.0.0.1:1", "fixture-org", edge)
		if _, err := mgmt.RevertReviewedOps(t.Context(), ops, beforeOps, deployedRaw); !errors.Is(err, ErrRevertDrifted) {
			t.Fatalf("expected ErrRevertDrifted on multivariate drift, got %v", err)
		}
	})

	t.Run("rejects revert when target segment rules changed", func(t *testing.T) {
		edge := makeMutatedEdge(t, func(doc map[string]any) {
			project := doc["project"].(map[string]any)
			for _, segAny := range project["segments"].([]any) {
				seg := segAny.(map[string]any)
				if seg["name"] == standardSegment {
					seg["rules"] = []map[string]any{
						{"type": "ALL", "conditions": []map[string]any{{"operator": "EQUAL", "property": "account_tier", "value": "drifted"}}},
					}
				}
			}
		})
		mgmt := NewManagementClient("http://127.0.0.1:1", "fixture-org", edge)
		if _, err := mgmt.RevertReviewedOps(t.Context(), ops, beforeOps, deployedRaw); !errors.Is(err, ErrRevertDrifted) {
			t.Fatalf("expected ErrRevertDrifted on segment rule drift, got %v", err)
		}
	})
}
