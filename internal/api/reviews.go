package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Namanjs/breaker/internal/config"
	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
	"github.com/Namanjs/breaker/internal/mcp"
	"github.com/jackc/pgx/v5"
)

const (
	reviewDriftedCode    = "REVIEW_DRIFTED"
	reviewDriftedMessage = "Policy state or replay impact changed since review; review and approve the updated preview"
)

type reviewDriftResponse struct {
	Error              string                  `json:"error"`
	Code               string                  `json:"code"`
	SupersededReviewID *int64                  `json:"superseded_review_id,omitempty"`
	FreshReview        *db.PolicyReview        `json:"fresh_review"`
	DryRun             *flagsmith.DryRunReport `json:"dry_run"`
}

type authenticatedOperator struct {
	ID   string
	Role string
}

type operatorContextKey struct{}

func authenticatedAuthor(r *http.Request) (string, bool) {
	if op, ok := r.Context().Value(operatorContextKey{}).(authenticatedOperator); ok {
		if v := strings.TrimSpace(op.ID); v != "" {
			return v, true
		}
	}
	return "", false
}

func operatorID(r *http.Request, explicit string) string {
	if op, ok := r.Context().Value(operatorContextKey{}).(authenticatedOperator); ok {
		if v := strings.TrimSpace(op.ID); v != "" {
			return v
		}
		return "operator"
	}
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	if v := strings.TrimSpace(r.Header.Get("X-Operator-Id")); v != "" {
		return v
	}
	return "operator"
}

func (s *Server) listReviews(w http.ResponseWriter, r *http.Request) {
	if s.Store == nil {
		fail(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	reviews, err := s.Store.ListPolicyReviews(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, "reviews unavailable")
		return
	}
	writeJSON(w, http.StatusOK, reviews)
}

func (s *Server) getReview(w http.ResponseWriter, r *http.Request) {
	if s.Store == nil {
		fail(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		fail(w, http.StatusBadRequest, "review id must be a positive integer")
		return
	}
	review, err := s.Store.GetPolicyReview(r.Context(), id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		fail(w, http.StatusNotFound, "review not found")
	case err != nil:
		fail(w, http.StatusInternalServerError, "review unavailable")
	default:
		writeJSON(w, http.StatusOK, review)
	}
}

func (s *Server) createReview(w http.ResponseWriter, r *http.Request) {
	if !s.requireOperatorRole(w, r, config.OperatorRoleAuthor) {
		return
	}
	if s.Store == nil {
		fail(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	var input struct {
		Prompt    string               `json:"prompt"`
		Summary   string               `json:"summary"`
		Rationale string               `json:"rationale"`
		Ops       []flagsmith.PolicyOp `json:"ops"`
	}
	if !readJSON(w, r, &input, false) {
		return
	}
	_, doc, runs, report := s.simulateWithInputs(w, r.Context(), input.Ops)
	if report == nil {
		return
	}
	proposedBy, authorAuthed := authenticatedAuthor(r)
	review, err := buildAndPersistReview(
		r.Context(), s.Store, input.Prompt, input.Summary, input.Rationale,
		input.Ops, doc, runs, report, proposedBy, authorAuthed,
	)
	if err != nil {
		fail(w, http.StatusInternalServerError, "could not persist policy review")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"review":  review,
		"dry_run": report,
	})
}

func (s *Server) approveReview(w http.ResponseWriter, r *http.Request) {
	if !s.requireOperatorRole(w, r, config.OperatorRoleApprover) {
		return
	}
	if !s.requireManagement(w) {
		return
	}
	if s.Store == nil {
		fail(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		fail(w, http.StatusBadRequest, "review id must be a positive integer")
		return
	}
	var input struct {
		ReviewedBy string `json:"reviewed_by"`
	}
	if !readJSON(w, r, &input, true) {
		return
	}
	reviewedBy := operatorID(r, input.ReviewedBy)

	s.mutations.Lock()
	defer s.mutations.Unlock()

	review, err := s.Store.GetPolicyReview(r.Context(), id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		fail(w, http.StatusNotFound, "review not found")
		return
	case err != nil:
		fail(w, http.StatusInternalServerError, "review unavailable")
		return
	case review.Status != "pending":
		fail(w, http.StatusConflict, fmt.Sprintf("review %d is already %s", review.ID, review.Status))
		return
	}
	if len(s.OperatorTokens) > 0 {
		proposedBy := strings.TrimSpace(review.ProposedBy)
		if !review.AuthorAuthenticated || proposedBy == "" {
			fail(w, http.StatusConflict, "review has no authenticated author and must be recreated before approval")
			return
		}
		if strings.EqualFold(strings.TrimSpace(reviewedBy), proposedBy) {
			fail(w, http.StatusForbidden, "self-approval is not allowed; a different approver must approve this review")
			return
		}
	}

	var ops []flagsmith.PolicyOp
	if err := json.Unmarshal(review.OpsJSON, &ops); err != nil {
		fail(w, http.StatusInternalServerError, "cannot decode review operations")
		return
	}
	s.verifyAndApproveReview(w, r, &review, review.Prompt, review.Summary, review.Rationale, ops, reviewedBy)
}

func (s *Server) verifyAndApproveReview(
	w http.ResponseWriter, r *http.Request, review *db.PolicyReview,
	prompt, summary, rationale string, ops []flagsmith.PolicyOp, reviewedBy string,
) {
	proposal := flagsmith.PolicyProposal{
		Summary:   summary,
		Rationale: rationale,
		Ops:       ops,
	}

	raw, doc, frozenRuns := s.replayFrozenInputs(w, r.Context(), review.ReviewedCallIDs)
	if doc == nil {
		return
	}
	freshReport := simulateInputs(w, r.Context(), raw, doc, frozenRuns, ops)
	if freshReport == nil {
		return
	}
	freshBaseline := flagsmith.BaselineRevisionHash(doc)
	freshTraceFP := flagsmith.TraceFingerprint(frozenRuns)
	freshReportHash, err := flagsmith.ReviewReportHash(freshBaseline, freshTraceFP, ops, freshReport)
	if err != nil {
		fail(w, http.StatusInternalServerError, "cannot hash dry-run report")
		return
	}
	if freshBaseline != review.BaselineEnvRevision || freshTraceFP != review.TraceFingerprint || freshReportHash != review.ReportHash {
		s.supersedeWithCurrentTraces(w, r.Context(), review, prompt, summary, rationale, ops)
		return
	}

	deployment, result, approvedReview, drifted, ok := s.applyAndPersistReviewed(
		w, r, prompt, proposal, freshReport, raw, doc, freshBaseline, review.ID, review.ProposedBy, reviewedBy,
	)
	if drifted {
		s.supersedeWithCurrentTraces(w, r.Context(), review, prompt, summary, rationale, ops)
		return
	}
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"review":       approvedReview,
		"deployment":   deployment,
		"apply_result": result,
		"dry_run":      freshReport,
	})
}

func (s *Server) supersedeWithCurrentTraces(
	w http.ResponseWriter,
	ctx context.Context,
	oldReview *db.PolicyReview,
	prompt, summary, rationale string,
	ops []flagsmith.PolicyOp,
) {
	raw, doc, runs := s.replayInputs(w, ctx)
	if doc == nil {
		return
	}
	freshReport := simulateInputs(w, ctx, raw, doc, runs, ops)
	if freshReport == nil {
		return
	}
	s.supersedeAndRespondDrift(w, ctx, oldReview, prompt, summary, rationale, ops, doc, runs, freshReport)
}

func collectReviewedCallIDs(runs []db.RunWithCalls) []int64 {
	ids := make([]int64, 0)
	for _, run := range runs {
		for _, call := range run.Calls {
			ids = append(ids, call.ID)
		}
	}
	return ids
}

func buildReviewRecord(
	prompt, summary, rationale string,
	ops []flagsmith.PolicyOp,
	doc *flagsmith.EnvironmentDocument,
	runs []db.RunWithCalls,
	report *flagsmith.DryRunReport,
	proposedBy string,
	authorAuthenticated bool,
) (db.PolicyReview, error) {
	opsJSON, err := json.Marshal(ops)
	if err != nil {
		return db.PolicyReview{}, err
	}
	reportJSON, err := json.Marshal(report)
	if err != nil {
		return db.PolicyReview{}, err
	}
	baselineRev := flagsmith.BaselineRevisionHash(doc)
	traceFP := flagsmith.TraceFingerprint(runs)
	reportHash, err := flagsmith.ReviewReportHash(baselineRev, traceFP, ops, report)
	if err != nil {
		return db.PolicyReview{}, err
	}
	return db.PolicyReview{
		Prompt:              prompt,
		Summary:             summary,
		Rationale:           rationale,
		OpsJSON:             opsJSON,
		BaselineEnvRevision: baselineRev,
		TraceFingerprint:    traceFP,
		ReviewedCallIDs:     collectReviewedCallIDs(runs),
		ReportJSON:          reportJSON,
		ReportHash:          reportHash,
		Status:              "pending",
		ProposedBy:          strings.TrimSpace(proposedBy),
		AuthorAuthenticated: authorAuthenticated,
	}, nil
}

func buildAndPersistReview(
	ctx context.Context,
	store *db.Store,
	prompt, summary, rationale string,
	ops []flagsmith.PolicyOp,
	doc *flagsmith.EnvironmentDocument,
	runs []db.RunWithCalls,
	report *flagsmith.DryRunReport,
	proposedBy string,
	authorAuthenticated bool,
) (*db.PolicyReview, error) {
	rec, err := buildReviewRecord(prompt, summary, rationale, ops, doc, runs, report, proposedBy, authorAuthenticated)
	if err != nil {
		return nil, err
	}
	id, err := store.InsertPolicyReview(ctx, rec)
	if err != nil {
		return nil, err
	}
	created, err := store.GetPolicyReview(ctx, id)
	if err != nil {
		return nil, err
	}
	return &created, nil
}

func (s *Server) supersedeAndRespondDrift(
	w http.ResponseWriter,
	ctx context.Context,
	oldReview *db.PolicyReview,
	prompt, summary, rationale string,
	ops []flagsmith.PolicyOp,
	doc *flagsmith.EnvironmentDocument,
	runs []db.RunWithCalls,
	freshReport *flagsmith.DryRunReport,
) {
	var proposedBy string
	var authorAuthed bool
	if oldReview != nil {
		proposedBy = oldReview.ProposedBy
		authorAuthed = oldReview.AuthorAuthenticated
	}
	freshRec, err := buildReviewRecord(prompt, summary, rationale, ops, doc, runs, freshReport, proposedBy, authorAuthed)
	if err != nil {
		fail(w, http.StatusInternalServerError, "cannot build updated policy review")
		return
	}
	var freshReview db.PolicyReview
	err = s.Store.WithTx(ctx, func(tx *db.Store) error {
		freshID, err := tx.InsertPolicyReview(ctx, freshRec)
		if err != nil {
			return err
		}
		if oldReview != nil {
			if err := tx.MarkPolicyReviewSuperseded(ctx, oldReview.ID, freshID); err != nil {
				return err
			}
		}
		freshReview, err = tx.GetPolicyReview(ctx, freshID)
		return err
	})
	if err != nil {
		if errors.Is(err, db.ErrReviewNotPending) {
			fail(w, http.StatusConflict, "review is no longer pending")
			return
		}
		fail(w, http.StatusInternalServerError, "could not persist replacement policy review")
		return
	}
	resp := reviewDriftResponse{
		Error:       reviewDriftedMessage,
		Code:        reviewDriftedCode,
		FreshReview: &freshReview,
		DryRun:      freshReport,
	}
	if oldReview != nil {
		id := oldReview.ID
		resp.SupersededReviewID = &id
	}
	writeJSON(w, http.StatusConflict, resp)
}

func (s *Server) applyAndPersistReviewed(
	w http.ResponseWriter, r *http.Request, prompt string,
	proposal flagsmith.PolicyProposal, report *flagsmith.DryRunReport,
	baselineRaw []byte, baselineDoc *flagsmith.EnvironmentDocument,
	expectedBaselineRev string, reviewID int64, proposedBy, approvedBy string,
) (*db.PolicyDeployment, *flagsmith.ApplyResult, *db.PolicyReview, bool, bool) {
	opsJSON, err := json.Marshal(proposal.Ops)
	if err != nil {
		fail(w, http.StatusBadRequest, "cannot encode policy operations")
		return nil, nil, nil, false, false
	}
	overlaps, err := s.Store.HasPublishingPolicyOverlap(r.Context(), opsJSON)
	if err != nil {
		fail(w, http.StatusInternalServerError, "could not check in-flight publish attempts")
		return nil, nil, nil, false, false
	}
	if overlaps {
		fail(w, http.StatusConflict, "an unresolved publish attempt already targets the same policy; reconcile it before publishing again")
		return nil, nil, nil, false, false
	}
	reportJSON, err := json.Marshal(report)
	if err != nil {
		fail(w, http.StatusInternalServerError, "cannot encode dry-run report")
		return nil, nil, nil, false, false
	}
	beforeOps, err := flagsmith.CaptureBeforeSnapshot(baselineDoc, proposal.Ops)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return nil, nil, nil, false, false
	}
	beforeJSON, err := json.Marshal(beforeOps)
	if err != nil {
		fail(w, http.StatusInternalServerError, "cannot encode baseline snapshot")
		return nil, nil, nil, false, false
	}
	expectedEnvJSON, err := flagsmith.PatchEnvironmentDocument(baselineRaw, proposal.Ops)
	if err != nil {
		fail(w, http.StatusInternalServerError, "cannot compute intended post-publish state")
		return nil, nil, nil, false, false
	}
	if r.Context().Err() != nil {
		return nil, nil, nil, false, false
	}
	// Finish tracking the write even if the browser disconnects.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 45*time.Second)
	defer cancel()

	// Phase 1: Persist durable publish attempt before contacting Flagsmith.
	var deploymentID int64
	err = s.Store.WithTx(ctx, func(tx *db.Store) error {
		var err error
		deploymentID, err = tx.InsertPolicyDeployment(ctx, db.PolicyDeployment{
			Prompt: prompt, Summary: proposal.Summary, Rationale: proposal.Rationale,
			OpsJSON: opsJSON, BeforeSnapshotJSON: beforeJSON, WhatIfSummaryJSON: reportJSON,
			Status: "publishing", ApprovalMode: "human_approved", ReviewID: &reviewID,
			ProposedBy: strings.TrimSpace(proposedBy), ApprovedBy: approvedBy,
			BaselineEnvJSON: baselineRaw, ExpectedEnvJSON: expectedEnvJSON,
		})
		if err != nil {
			return err
		}
		return tx.MarkPolicyReviewPublishing(ctx, reviewID, deploymentID, approvedBy)
	})
	if err != nil {
		if errors.Is(err, db.ErrReviewNotPending) {
			fail(w, http.StatusConflict, "review is no longer pending")
			return nil, nil, nil, false, false
		}
		fail(w, http.StatusInternalServerError, "could not record publish attempt")
		return nil, nil, nil, false, false
	}

	// Phase 2: Publish remotely to Flagsmith.
	result, err := s.Management.ApplyOpsWithBaselineCheck(ctx, proposal.Ops, expectedBaselineRev)
	if err != nil {
		if errors.Is(err, flagsmith.ErrBaselineDrifted) {
			_ = s.Store.WithTx(ctx, func(tx *db.Store) error {
				return tx.AbortPublishingDeployment(ctx, deploymentID, reviewID)
			})
			return nil, nil, nil, true, false
		}
		// Keep the publishing attempt intact for reconciliation so an in-flight or
		// timed-out remote write is never lost or blindly overwritten.
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":         "Flagsmith publish did not confirm; reconcile the deployment before retrying",
			"code":          "PUBLISH_INCOMPLETE",
			"deployment_id": deploymentID,
			"review_id":     reviewID,
		})
		return nil, nil, nil, false, false
	}

	beforeFinal := beforeJSON
	if len(result.BeforeOps) > 0 {
		if encoded, encErr := json.Marshal(result.BeforeOps); encErr == nil {
			beforeFinal = encoded
		}
	}

	// Phase 3: Finalize the persisted publish attempt as applied.
	publishedAt := time.Now().UTC()
	var deployment db.PolicyDeployment
	var approvedReview *db.PolicyReview
	err = s.Store.WithTx(ctx, func(tx *db.Store) error {
		if err := tx.FinalizePublishingDeployment(ctx, deploymentID, reviewID, beforeFinal,
			result.DeployedEnvJSON, result.PolicyRevision, approvedBy, publishedAt); err != nil {
			return err
		}
		rev, err := tx.GetPolicyReview(ctx, reviewID)
		if err != nil {
			return err
		}
		approvedReview = &rev
		deployment, err = tx.GetPolicyDeployment(ctx, deploymentID)
		return err
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error":         "Flagsmith updated but deployment finalization failed; reconcile the deployment",
			"code":          "PUBLISH_FINALIZE_FAILED",
			"deployment_id": deploymentID,
			"review_id":     reviewID,
		})
		return nil, nil, nil, false, false
	}
	if s.Poller != nil {
		if err := s.Poller.SyncNow(ctx); err != nil {
			result.Synced = false
		}
	}
	if s.Broker != nil {
		s.Broker.Publish(mcp.Event{Type: "policy_applied", DeploymentID: deploymentID})
	}
	return &deployment, result, approvedReview, false, true
}

func (s *Server) reconcileDeployment(w http.ResponseWriter, r *http.Request) {
	if !s.requireOperatorRole(w, r, config.OperatorRoleApprover) {
		return
	}
	if !s.requireManagement(w) {
		return
	}
	if s.Store == nil {
		fail(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		fail(w, http.StatusBadRequest, "deployment id must be a positive integer")
		return
	}
	var input struct {
		Abort bool `json:"abort"`
	}
	if !readJSON(w, r, &input, true) {
		return
	}

	s.mutations.Lock()
	defer s.mutations.Unlock()

	deployment, err := s.Store.GetPolicyDeployment(r.Context(), id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		fail(w, http.StatusNotFound, "deployment not found")
		return
	case err != nil:
		fail(w, http.StatusInternalServerError, "deployment unavailable")
		return
	case deployment.Status != "publishing":
		fail(w, http.StatusConflict, fmt.Sprintf("deployment %d is %s and does not need reconciliation", deployment.ID, deployment.Status))
		return
	}
	if len(deployment.BaselineEnvJSON) == 0 || len(deployment.ExpectedEnvJSON) == 0 {
		fail(w, http.StatusConflict, "deployment is missing baseline or expected state snapshots for reconciliation")
		return
	}
	baselineFP, err := flagsmith.PolicyStateFingerprintFromRaw(deployment.BaselineEnvJSON)
	if err != nil {
		fail(w, http.StatusInternalServerError, "cannot parse deployment baseline snapshot")
		return
	}
	expectedFP, err := flagsmith.PolicyStateFingerprintFromRaw(deployment.ExpectedEnvJSON)
	if err != nil {
		fail(w, http.StatusInternalServerError, "cannot parse deployment expected snapshot")
		return
	}

	liveRaw, liveDoc, err := s.Edge.FetchEnvironmentDocument(r.Context())
	if err != nil {
		fail(w, http.StatusBadGateway, "Flagsmith state unavailable")
		return
	}
	liveFP := flagsmith.PolicyStateFingerprint(liveDoc)

	var reviewID int64
	if deployment.ReviewID != nil {
		reviewID = *deployment.ReviewID
	}

	switch {
	case liveFP == expectedFP:
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
		defer cancel()
		publishedAt := time.Now().UTC()
		effectiveRev := flagsmith.BaselineRevisionHash(liveDoc)
		var updatedDeployment db.PolicyDeployment
		var updatedReview *db.PolicyReview
		err := s.Store.WithTx(ctx, func(tx *db.Store) error {
			if err := tx.FinalizePublishingDeployment(ctx, deployment.ID, reviewID, nil,
				liveRaw, effectiveRev, deployment.ApprovedBy, publishedAt); err != nil {
				return err
			}
			var err error
			updatedDeployment, err = tx.GetPolicyDeployment(ctx, deployment.ID)
			if err != nil {
				return err
			}
			if reviewID > 0 {
				rev, err := tx.GetPolicyReview(ctx, reviewID)
				if err != nil {
					return err
				}
				updatedReview = &rev
			}
			return nil
		})
		if err != nil {
			fail(w, http.StatusInternalServerError, "could not finalize reconciled deployment")
			return
		}
		if s.Poller != nil {
			_ = s.Poller.SyncNow(ctx)
		}
		if s.Broker != nil {
			s.Broker.Publish(mcp.Event{Type: "policy_applied", DeploymentID: deployment.ID})
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"outcome":    "reconciled_applied",
			"deployment": updatedDeployment,
			"review":     updatedReview,
		})

	case liveFP == baselineFP:
		if !input.Abort {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":         "Flagsmith still matches the baseline; the publish may still be propagating. Retry reconcile or pass {\"abort\":true} once confirmed not applied",
				"code":          "PUBLISH_AMBIGUOUS",
				"deployment_id": deployment.ID,
				"review_id":     deployment.ReviewID,
			})
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
		defer cancel()
		var abortedDeployment db.PolicyDeployment
		var restoredReview *db.PolicyReview
		err := s.Store.WithTx(ctx, func(tx *db.Store) error {
			if err := tx.AbortPublishingDeployment(ctx, deployment.ID, reviewID); err != nil {
				return err
			}
			var err error
			abortedDeployment, err = tx.GetPolicyDeployment(ctx, deployment.ID)
			if err != nil {
				return err
			}
			if reviewID > 0 {
				rev, err := tx.GetPolicyReview(ctx, reviewID)
				if err != nil {
					return err
				}
				restoredReview = &rev
			}
			return nil
		})
		if err != nil {
			fail(w, http.StatusInternalServerError, "could not abort publishing deployment")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"outcome":    "aborted_not_applied",
			"deployment": abortedDeployment,
			"review":     restoredReview,
		})

	default:
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":         "Flagsmith state matches neither the baseline nor the reviewed target; inspect Flagsmith before taking further action",
			"code":          "RECONCILE_CONFLICT",
			"deployment_id": deployment.ID,
			"review_id":     deployment.ReviewID,
		})
	}
}
