package flagsmith

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Namanjs/breaker/internal/db"
)

func TestVerifyDeployment(t *testing.T) {
	rawBaseline := readFixture(t)
	ops := []PolicyOp{
		transferCap(standardSegment, 1, 50),
	}
	rawDeployed, err := PatchEnvironmentDocument(rawBaseline, ops)
	requireOK(t, err)
	deployedDoc, err := parseEnvironmentDocument(rawDeployed)
	requireOK(t, err)
	effectiveRev := BaselineRevisionHash(deployedDoc)

	reviewID := int64(42)
	deployment := db.PolicyDeployment{
		ID:                      7,
		ReviewID:                &reviewID,
		Status:                  "applied",
		EffectivePolicyRevision: effectiveRev,
	}

	makeCall := func(id int64, step int, tool, decision, matchedFlag, rev string, args, traits string) ObservedCall {
		var flagPtr *string
		if matchedFlag != "" {
			f := matchedFlag
			flagPtr = &f
		}
		return ObservedCall{
			ToolCall: db.ToolCall{
				ID:                 id,
				RunID:              "live-run-1",
				StepIndex:          step,
				ToolName:           tool,
				ArgumentsJSON:      json.RawMessage(args),
				ResolvedTraitsJSON: json.RawMessage(traits),
				Decision:           decision,
				MatchedFlag:        flagPtr,
				PolicyRevision:     rev,
			},
			AgentID: "finance-bot",
			Env:     "prod",
			Tier:    "standard",
		}
	}

	t.Run("insufficient_evidence when zero post-deploy calls exist", func(t *testing.T) {
		v, err := VerifyDeployment(t.Context(), rawDeployed, deployment, ops, nil)
		requireOK(t, err)
		if v.Status != "insufficient_evidence" || v.MatchingAttempts != 0 ||
			v.PostDeployCallsObserved != 0 || v.MatchingRevisionCalls != 0 ||
			!strings.Contains(v.Summary, "Insufficient evidence") {
			t.Fatalf("unexpected verification: %+v", v)
		}
	})

	t.Run("insufficient_evidence when only preserved or non-matching calls exist", func(t *testing.T) {
		observed := []ObservedCall{
			makeCall(1, 1, "read_data", "ALLOWED", "", effectiveRev, `{"record_id":"REC-1"}`, `{"account_tier":"standard","env":"prod"}`),
			makeCall(2, 2, "transfer_funds", "ALLOWED", transferPolicy, effectiveRev, `{"record_id":"REC-1","amount":25}`, `{"account_tier":"standard","env":"prod","amount":25}`),
		}
		v, err := VerifyDeployment(t.Context(), rawDeployed, deployment, ops, observed)
		requireOK(t, err)
		if v.Status != "insufficient_evidence" || v.MatchingAttempts != 0 ||
			v.PreservedAllowedCount != 2 || v.MatchingRevisionCalls != 2 || v.UnattributedCalls != 0 ||
			!strings.Contains(v.Summary, "2 preserved calls observed") {
			t.Fatalf("unexpected verification: %+v", v)
		}
	})

	t.Run("verified when matching attempts are blocked under effective revision with matching flag", func(t *testing.T) {
		observed := []ObservedCall{
			makeCall(1, 1, "transfer_funds", "BLOCKED_REMOTE_CONFIG", transferPolicy, effectiveRev, `{"record_id":"REC-1","amount":200}`, `{"account_tier":"standard","env":"prod","amount":200}`),
			makeCall(2, 2, "transfer_funds", "BLOCKED_REMOTE_CONFIG", transferPolicy, effectiveRev, `{"record_id":"REC-2","amount":120}`, `{"account_tier":"standard","env":"prod","amount":120}`),
			makeCall(3, 3, "transfer_funds", "ALLOWED", transferPolicy, effectiveRev, `{"record_id":"REC-3","amount":25}`, `{"account_tier":"standard","env":"prod","amount":25}`),
			makeCall(4, 4, "read_data", "ALLOWED", "", effectiveRev, `{"record_id":"REC-3"}`, `{"account_tier":"standard","env":"prod"}`),
		}
		v, err := VerifyDeployment(t.Context(), rawDeployed, deployment, ops, observed)
		requireOK(t, err)
		if v.Status != "verified" || v.MatchingAttempts != 2 || v.BlockedCount != 2 ||
			v.UnexpectedAllows != 0 || v.UnexpectedBlocks != 0 || v.MismatchedBlocks != 0 ||
			v.PreservedAllowedCount != 2 || v.MatchingRevisionCalls != 4 ||
			v.UnattributedCalls != 0 || v.Summary != "0 unexpected allows across 2 matching attempts (2 preserved calls allowed)" {
			t.Fatalf("unexpected verified result: %+v", v)
		}
		if len(v.Evidence) != 4 || v.Evidence[0].Outcome != "blocked_as_expected" || v.Evidence[2].Outcome != "preserved_allow" {
			t.Fatalf("unexpected evidence items: %+v", v.Evidence)
		}
	})

	t.Run("regression_detected when matching attempt logged ALLOWED under effective revision", func(t *testing.T) {
		observed := []ObservedCall{
			makeCall(1, 1, "transfer_funds", "BLOCKED_REMOTE_CONFIG", transferPolicy, effectiveRev, `{"record_id":"REC-1","amount":200}`, `{"account_tier":"standard","env":"prod","amount":200}`),
			makeCall(2, 2, "transfer_funds", "ALLOWED", transferPolicy, effectiveRev, `{"record_id":"REC-2","amount":350}`, `{"account_tier":"standard","env":"prod","amount":350}`),
		}
		v, err := VerifyDeployment(t.Context(), rawDeployed, deployment, ops, observed)
		requireOK(t, err)
		if v.Status != "regression_detected" || v.MatchingAttempts != 2 ||
			v.BlockedCount != 1 || v.UnexpectedAllows != 1 ||
			v.Summary != "Regression detected: 1 unexpected allow across 2 matching attempts" {
			t.Fatalf("unexpected regression result: %+v", v)
		}
		if v.Evidence[1].Outcome != "unexpected_allow" || v.Evidence[1].ExpectedDecision != "BLOCKED_REMOTE_CONFIG" {
			t.Fatalf("unexpected regression evidence item: %+v", v.Evidence[1])
		}
	})

	t.Run("regression_detected on BLOCKED_EVALUATION_ERROR or unexpected block of allowed call", func(t *testing.T) {
		observed := []ObservedCall{
			// Target call hit evaluation error instead of expected policy_transfer_funds block.
			makeCall(1, 1, "transfer_funds", "BLOCKED_EVALUATION_ERROR", "", effectiveRev, `{"record_id":"REC-1","amount":200}`, `{"account_tier":"standard","env":"prod","amount":200}`),
			// Allowed call was unexpectedly denied.
			makeCall(2, 2, "transfer_funds", "BLOCKED_EVALUATION_ERROR", "", effectiveRev, `{"record_id":"REC-2","amount":25}`, `{"account_tier":"standard","env":"prod","amount":25}`),
		}
		v, err := VerifyDeployment(t.Context(), rawDeployed, deployment, ops, observed)
		requireOK(t, err)
		if v.Status != "regression_detected" || v.MatchingAttempts != 1 ||
			v.BlockedCount != 0 || v.MismatchedBlocks != 1 || v.UnexpectedBlocks != 1 {
			t.Fatalf("expected regression_detected on evaluation errors and unexpected blocks, got: %+v", v)
		}
		if v.Evidence[0].Outcome != "mismatched_block" || v.Evidence[0].ExpectedFlag != transferPolicy ||
			v.Evidence[1].Outcome != "unexpected_block" {
			t.Fatalf("unexpected failure evidence items: %+v", v.Evidence)
		}

		// Even a single unexpected block alongside a properly blocked target must fail verification.
		onlyUnexpectedBlock := []ObservedCall{
			makeCall(1, 1, "transfer_funds", "BLOCKED_REMOTE_CONFIG", transferPolicy, effectiveRev, `{"record_id":"REC-1","amount":200}`, `{"account_tier":"standard","env":"prod","amount":200}`),
			makeCall(2, 2, "read_data", "BLOCKED_KILL_SWITCH", "tool_read_data", effectiveRev, `{"record_id":"REC-1"}`, `{"account_tier":"standard","env":"prod"}`),
		}
		v2, err := VerifyDeployment(t.Context(), rawDeployed, deployment, ops, onlyUnexpectedBlock)
		requireOK(t, err)
		if v2.Status != "regression_detected" || v2.BlockedCount != 1 || v2.UnexpectedBlocks != 1 {
			t.Fatalf("expected regression_detected when allowed call is unexpectedly blocked, got: %+v", v2)
		}
	})

	t.Run("out_of_scope_discrepancy when non-targeted flag predicts block but call was allowed", func(t *testing.T) {
		// Deployment only changed policy_transfer_funds, while saved snapshot also blocks prod modify_infra.
		observed := []ObservedCall{
			makeCall(1, 1, "transfer_funds", "BLOCKED_REMOTE_CONFIG", transferPolicy, effectiveRev, `{"record_id":"REC-1","amount":200}`, `{"account_tier":"standard","env":"prod","amount":200}`),
			makeCall(2, 2, "modify_infra", "ALLOWED", "", effectiveRev, `{"record_id":"SVC-1"}`, `{"account_tier":"standard","env":"prod"}`),
		}
		v, err := VerifyDeployment(t.Context(), rawDeployed, deployment, ops, observed)
		requireOK(t, err)
		if v.Status != "out_of_scope_discrepancy" ||
			v.OutOfScopeDiscrepancies != 1 ||
			v.PreservedAllowedCount != 0 ||
			v.UnexpectedAllows != 0 ||
			v.BlockedCount != 1 {
			t.Fatalf("expected out_of_scope_discrepancy with 0 preserved allows, got: %+v", v)
		}
		if v.Evidence[1].Outcome != "out_of_scope_unexpected_allow" {
			t.Fatalf("expected out_of_scope_unexpected_allow outcome, got: %+v", v.Evidence[1])
		}
	})

	t.Run("surfaces upstream_error on ALLOWED gateway admissions", func(t *testing.T) {
		okCall := makeCall(1, 1, "transfer_funds", "BLOCKED_REMOTE_CONFIG", transferPolicy, effectiveRev, `{"record_id":"REC-1","amount":200}`, `{"account_tier":"standard","env":"prod","amount":200}`)
		errCall := makeCall(2, 2, "transfer_funds", "ALLOWED", transferPolicy, effectiveRev, `{"record_id":"REC-2","amount":25}`, `{"account_tier":"standard","env":"prod","amount":25}`)
		errCall.ResponseJSON = json.RawMessage(`{"error":"upstream timeout"}`)
		v, err := VerifyDeployment(t.Context(), rawDeployed, deployment, ops, []ObservedCall{okCall, errCall})
		requireOK(t, err)
		if !v.Evidence[1].UpstreamError || v.Evidence[0].UpstreamError {
			t.Fatalf("expected upstream_error=true on failed ALLOWED call only, got: %+v", v.Evidence)
		}
	})

	t.Run("unattributed_calls counted separately for stale, empty, or missing deployed document", func(t *testing.T) {
		observed := []ObservedCall{
			makeCall(1, 1, "transfer_funds", "ALLOWED", transferPolicy, "older-revision-hash", `{"record_id":"REC-1","amount":500}`, `{"account_tier":"standard","env":"prod","amount":500}`),
			makeCall(2, 2, "transfer_funds", "ALLOWED", transferPolicy, "", `{"record_id":"REC-2","amount":500}`, `{"account_tier":"standard","env":"prod","amount":500}`),
			makeCall(3, 3, "transfer_funds", "BLOCKED_REMOTE_CONFIG", transferPolicy, effectiveRev, `{"record_id":"REC-3","amount":500}`, `{"account_tier":"standard","env":"prod","amount":500}`),
		}
		v, err := VerifyDeployment(t.Context(), rawDeployed, deployment, ops, observed)
		requireOK(t, err)
		if v.Status != "verified" || v.PostDeployCallsObserved != 3 ||
			v.MatchingRevisionCalls != 1 || v.UnattributedCalls != 2 ||
			v.MatchingAttempts != 1 || v.BlockedCount != 1 || v.UnexpectedAllows != 0 {
			t.Fatalf("unexpected unattributed handling: %+v", v)
		}
		if v.Evidence[0].Outcome != "unattributed" || v.Evidence[1].Outcome != "unattributed" || v.Evidence[2].Outcome != "blocked_as_expected" {
			t.Fatalf("unexpected evidence outcomes: %+v", v.Evidence)
		}

		// When deployment.EffectivePolicyRevision itself is empty, all calls must be unattributed.
		noRevDep := deployment
		noRevDep.EffectivePolicyRevision = ""
		vNoRev, err := VerifyDeployment(t.Context(), rawDeployed, noRevDep, ops, observed)
		requireOK(t, err)
		if vNoRev.Status != "insufficient_evidence" || vNoRev.MatchingRevisionCalls != 0 || vNoRev.UnattributedCalls != 3 {
			t.Fatalf("expected all calls unattributed when deployment revision is empty, got: %+v", vNoRev)
		}

		// When deployed snapshot document is missing, calls cannot be reassessed against a different live doc.
		vNoDoc, err := VerifyDeployment(t.Context(), nil, deployment, ops, observed)
		requireOK(t, err)
		if vNoDoc.Status != "insufficient_evidence" || vNoDoc.MatchingRevisionCalls != 0 || vNoDoc.UnattributedCalls != 3 {
			t.Fatalf("expected all calls unattributed when rawDeployedDoc is empty, got: %+v", vNoDoc)
		}
	})
}

func TestPolicyStateFingerprintIgnoresTimestampAndCoversSegmentRules(t *testing.T) {
	raw1 := readFixture(t)
	doc1, err := parseEnvironmentDocument(raw1)
	requireOK(t, err)

	// Changing updated_at must NOT change PolicyStateFingerprint.
	doc2, err := parseEnvironmentDocument(raw1)
	requireOK(t, err)
	doc2.UpdatedAt = "2099-01-01T00:00:00Z"
	if PolicyStateFingerprint(doc1) != PolicyStateFingerprint(doc2) {
		t.Fatal("PolicyStateFingerprint changed when only updated_at changed")
	}

	// Changing a segment's rules MUST change PolicyStateFingerprint.
	doc3, err := parseEnvironmentDocument(raw1)
	requireOK(t, err)
	if len(doc3.Project.Segments) == 0 {
		t.Fatal("fixture expected at least one segment")
	}
	doc3.Project.Segments[0].Rules = json.RawMessage(`[{"type":"ALL","conditions":[{"operator":"EQUAL","property":"account_tier","value":"changed"}]}]`)
	if PolicyStateFingerprint(doc1) == PolicyStateFingerprint(doc3) {
		t.Fatal("PolicyStateFingerprint failed to detect segment rule change")
	}

	// Changing identity_overrides MUST change PolicyStateFingerprint.
	doc4, err := parseEnvironmentDocument(raw1)
	requireOK(t, err)
	doc4.IdentityOverrides = []IdentityOverride{
		{
			Identifier: "finance-bot:run-1",
			IdentityFeatures: []FeatureState{
				{Feature: Feature{ID: 1, Name: transferPolicy}, Enabled: false},
			},
		},
	}
	if PolicyStateFingerprint(doc1) == PolicyStateFingerprint(doc4) {
		t.Fatal("PolicyStateFingerprint failed to detect identity override change")
	}

	// Changing multivariate_feature_state_values or swapping variant IDs MUST change PolicyStateFingerprint.
	doc5, err := parseEnvironmentDocument(raw1)
	requireOK(t, err)
	doc5.FeatureStates[0].MultivariateFeatureStateValues = []MultivariateFeatureStateValue{
		{ID: 10, MVFSValueUUID: "mv-1", PercentageAllocation: 50, MultivariateFeatureOption: &MultivariateFeatureOption{ID: 100, Value: "variant-a"}},
		{ID: 20, MVFSValueUUID: "mv-2", PercentageAllocation: 50, MultivariateFeatureOption: &MultivariateFeatureOption{ID: 200, Value: "variant-b"}},
	}
	if PolicyStateFingerprint(doc1) == PolicyStateFingerprint(doc5) {
		t.Fatal("PolicyStateFingerprint failed to detect multivariate allocation change")
	}

	doc6, err := parseEnvironmentDocument(raw1)
	requireOK(t, err)
	doc6.FeatureStates[0].MultivariateFeatureStateValues = []MultivariateFeatureStateValue{
		{ID: 20, MVFSValueUUID: "mv-2", PercentageAllocation: 50, MultivariateFeatureOption: &MultivariateFeatureOption{ID: 100, Value: "variant-a"}},
		{ID: 10, MVFSValueUUID: "mv-1", PercentageAllocation: 50, MultivariateFeatureOption: &MultivariateFeatureOption{ID: 200, Value: "variant-b"}},
	}
	if PolicyStateFingerprint(doc5) == PolicyStateFingerprint(doc6) {
		t.Fatal("PolicyStateFingerprint failed to detect swapped multivariate variant IDs")
	}
}
