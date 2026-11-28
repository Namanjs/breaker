package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Namanjs/breaker/internal/copilot"
	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/experiments"
	"github.com/Namanjs/breaker/internal/flagsmith"
	"github.com/Namanjs/breaker/internal/llm"
	"github.com/Namanjs/breaker/internal/mcp"
	"github.com/Namanjs/breaker/internal/runner"
	"github.com/Namanjs/breaker/internal/seed"
	"github.com/jackc/pgx/v5"
)

type Server struct {
	Store            *db.Store
	Edge             *flagsmith.EdgeClient
	Management       *flagsmith.ManagementClient
	Assistant        *copilot.RuleAssistant
	Broker           *SSEBroker
	Runner           *runner.Runner
	ExperimentRunner *experiments.Runner
	Gateway          http.Handler
	Poller           interface{ SyncNow(context.Context) error }

	mutations sync.Mutex
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/mcp", s.Gateway)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.Handle("GET /api/events", s.Broker)
	mux.HandleFunc("GET /api/flagsmith/state", s.state)
	mux.HandleFunc("GET /api/traces", s.traces)
	mux.HandleFunc("GET /api/records", s.records)
	mux.HandleFunc("GET /api/orders", s.records)
	mux.HandleFunc("GET /api/deployments", s.deployments)
	mux.HandleFunc("GET /api/reviews", s.listReviews)
	mux.HandleFunc("POST /api/reviews", s.createReview)
	mux.HandleFunc("GET /api/reviews/{id}", s.getReview)
	mux.HandleFunc("POST /api/reviews/{id}/approve", s.approveReview)
	mux.HandleFunc("POST /api/assistant/draft", s.draft)
	mux.HandleFunc("POST /api/dry-run", s.dryRun)
	mux.HandleFunc("POST /api/policies/apply", s.apply)
	mux.HandleFunc("POST /api/policies/{id}/revert", s.revert)
	mux.HandleFunc("GET /api/experiments", s.experimentOverview)
	mux.HandleFunc("POST /api/experiments/run", s.runExperiment)
	mux.HandleFunc("POST /api/experiments/promote", s.promoteExperiment)
	mux.HandleFunc("GET /api/demo/status", s.demoStatus)
	mux.HandleFunc("POST /api/demo/run-batch", s.runBatch)
	mux.HandleFunc("POST /api/demo/pause", s.controlBatch((*runner.Runner).Pause))
	mux.HandleFunc("POST /api/demo/resume", s.controlBatch((*runner.Runner).Resume))
	mux.HandleFunc("POST /api/demo/stop", s.controlBatch(func(r *runner.Runner) (runner.BatchStatus, error) {
		return r.Stop(), nil
	}))
	mux.HandleFunc("POST /api/demo/reset", s.reset)
	return cors(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern != "" {
			mux.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") {
			// Preserve ServeMux's 405 for known routes called with the wrong method.
			probe := *r
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				probe.Method = method
				if _, pattern := mux.Handler(&probe); pattern != "" {
					mux.ServeHTTP(w, r)
					return
				}
			}
			fail(w, http.StatusNotFound, "API route not found")
			return
		}
		mux.ServeHTTP(w, r)
	}))
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	_, doc, err := s.Edge.FetchEnvironmentDocument(r.Context())
	if err != nil {
		fail(w, http.StatusBadGateway, "Flagsmith state unavailable")
		return
	}
	writeJSON(w, http.StatusOK, doc.Summary())
}

func (s *Server) traces(w http.ResponseWriter, r *http.Request) {
	runs, err := s.Store.ListRunsWithCalls(r.Context(), r.URL.Query().Get("source"))
	if err != nil {
		fail(w, http.StatusInternalServerError, "traces unavailable")
		return
	}
	writeJSON(w, http.StatusOK, runs)
}

func (s *Server) records(w http.ResponseWriter, r *http.Request) {
	records, err := s.Store.ListRecords(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, "records unavailable")
		return
	}
	writeJSON(w, http.StatusOK, records)
}

func (s *Server) deployments(w http.ResponseWriter, r *http.Request) {
	deployments, err := s.Store.ListPolicyDeployments(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, "deployments unavailable")
		return
	}
	writeJSON(w, http.StatusOK, deployments)
}

type draftResponse struct {
	Proposal           flagsmith.PolicyProposal        `json:"proposal"`
	DryRun             *flagsmith.DryRunReport         `json:"dry_run"`
	EnvironmentSummary *flagsmith.EnvironmentSummary   `json:"environment"`
	AutoApprove        flagsmith.AutoApproveAssessment `json:"auto_approve"`
	AutoApplied        bool                            `json:"auto_applied"`
	Deployment         *db.PolicyDeployment            `json:"deployment,omitempty"`
	ApplyResult        *flagsmith.ApplyResult          `json:"apply_result,omitempty"`
	Review             *db.PolicyReview                `json:"review,omitempty"`
}

func (s *Server) draft(w http.ResponseWriter, r *http.Request) {
	var input copilot.DraftRequest
	if !readJSON(w, r, &input, false) {
		return
	}
	if err := input.Validate(); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.Assistant == nil {
		fail(w, http.StatusServiceUnavailable, llm.ErrMissingKey.Error())
		return
	}

	raw, doc, runs := s.replayInputs(w, r.Context())
	if doc == nil {
		return
	}
	result, err := s.Assistant.Draft(r.Context(), input, raw, doc, runs)
	switch {
	case errors.Is(err, copilot.ErrInvalidDraft):
		fail(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, llm.ErrMissingKey):
		fail(w, http.StatusServiceUnavailable, err.Error())
	case err != nil:
		fail(w, http.StatusBadGateway, "unable to draft a valid policy")
	default:
		prompt := strings.TrimSpace(input.Prompt)
		if prompt == "" && input.IncidentCallID != nil {
			prompt = fmt.Sprintf("Auto-guard incident call #%d", *input.IncidentCallID)
		}
		var review *db.PolicyReview
		if s.Store != nil {
			review, err = buildAndPersistReview(
				r.Context(), s.Store, prompt, result.Proposal.Summary, result.Proposal.Rationale,
				result.Proposal.Ops, doc, runs, result.DryRun,
			)
			if err != nil {
				fail(w, http.StatusInternalServerError, "could not persist policy review")
				return
			}
		}
		assessment := flagsmith.EvaluateAutoApproveGuard(doc, result.DryRun, result.Proposal.Ops, input.IncidentCallID)
		resp := draftResponse{
			Proposal:           result.Proposal,
			DryRun:             result.DryRun,
			EnvironmentSummary: result.EnvironmentSummary,
			AutoApprove:        assessment,
			AutoApplied:        false,
			Review:             review,
		}
		if assessment.FlagEnabled && assessment.Eligible {
			if s.Management == nil {
				resp.AutoApprove.Mode = "human_required"
				resp.AutoApprove.Reasons = append(resp.AutoApprove.Reasons, "FLAGSMITH_ORG_API_KEY is not configured; cannot auto-apply")
			} else {
				var reviewID *int64
				var expectedBaseline string
				if review != nil {
					reviewID = &review.ID
					expectedBaseline = review.BaselineEnvRevision
				}
				deployment, applyResult, approvedReview, drifted, ok := s.lockAndAutoApply(
					w, r, prompt, result.Proposal, result.DryRun, expectedBaseline, reviewID, review,
				)
				if drifted || !ok {
					return
				}
				resp.AutoApplied = true
				resp.Deployment = deployment
				resp.ApplyResult = applyResult
				if approvedReview != nil {
					resp.Review = approvedReview
				}
			}
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

func (s *Server) lockAndAutoApply(
	w http.ResponseWriter, r *http.Request, prompt string,
	proposal flagsmith.PolicyProposal, dryRun *flagsmith.DryRunReport,
	expectedBaseline string, reviewID *int64, review *db.PolicyReview,
) (*db.PolicyDeployment, *flagsmith.ApplyResult, *db.PolicyReview, bool, bool) {
	s.mutations.Lock()
	defer s.mutations.Unlock()

	deployment, applyResult, approvedReview, drifted, ok := s.applyAndPersistReviewed(
		w, r, prompt, proposal, dryRun, "autonomous_guard", expectedBaseline, reviewID, flagsmith.AutoApproveFlag,
	)
	if drifted {
		raw2, doc2, runs2 := s.replayInputs(w, r.Context())
		if doc2 == nil {
			return nil, nil, nil, true, false
		}
		freshReport := simulateInputs(w, r.Context(), raw2, doc2, runs2, proposal.Ops)
		if freshReport == nil {
			return nil, nil, nil, true, false
		}
		s.supersedeAndRespondDrift(w, r.Context(), review, prompt, proposal.Summary, proposal.Rationale, proposal.Ops, doc2, runs2, freshReport)
		return nil, nil, nil, true, false
	}
	return deployment, applyResult, approvedReview, false, ok
}

func (s *Server) replayInputs(w http.ResponseWriter, ctx context.Context) ([]byte, *flagsmith.EnvironmentDocument, []db.RunWithCalls) {
	raw, doc, err := s.Edge.FetchEnvironmentDocument(ctx)
	if err != nil {
		fail(w, http.StatusBadGateway, "Flagsmith state unavailable")
		return nil, nil, nil
	}
	runs, err := s.Store.ListRunsWithCalls(ctx, "")
	if err != nil {
		fail(w, http.StatusInternalServerError, "traces unavailable")
		return nil, nil, nil
	}
	return raw, doc, runs
}

func (s *Server) simulate(w http.ResponseWriter, ctx context.Context, ops []flagsmith.PolicyOp) *flagsmith.DryRunReport {
	_, _, _, report := s.simulateWithInputs(w, ctx, ops)
	return report
}

func (s *Server) simulateWithInputs(w http.ResponseWriter, ctx context.Context, ops []flagsmith.PolicyOp) ([]byte, *flagsmith.EnvironmentDocument, []db.RunWithCalls, *flagsmith.DryRunReport) {
	raw, doc, runs := s.replayInputs(w, ctx)
	if doc == nil {
		return nil, nil, nil, nil
	}
	report := simulateInputs(w, ctx, raw, doc, runs, ops)
	if report == nil {
		return nil, nil, nil, nil
	}
	return raw, doc, runs, report
}

func simulateInputs(w http.ResponseWriter, ctx context.Context, raw []byte, doc *flagsmith.EnvironmentDocument, runs []db.RunWithCalls, ops []flagsmith.PolicyOp) *flagsmith.DryRunReport {
	if err := flagsmith.ValidateProposalOps(doc, ops); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return nil
	}
	if err := flagsmith.ValidatePolicyConfigs(ops); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return nil
	}
	report, err := flagsmith.Simulate(ctx, raw, runs, ops)
	if err != nil {
		fail(w, http.StatusBadGateway, "dry-run simulation failed")
		return nil
	}
	return report
}

type dryRunResponse struct {
	*flagsmith.DryRunReport
	Review *db.PolicyReview `json:"review,omitempty"`
}

func (s *Server) dryRun(w http.ResponseWriter, r *http.Request) {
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
	var review *db.PolicyReview
	if s.Store != nil {
		var err error
		review, err = buildAndPersistReview(r.Context(), s.Store, input.Prompt, input.Summary, input.Rationale, input.Ops, doc, runs, report)
		if err != nil {
			fail(w, http.StatusInternalServerError, "could not persist policy review")
			return
		}
	}
	writeJSON(w, http.StatusOK, dryRunResponse{DryRunReport: report, Review: review})
}

func (s *Server) apply(w http.ResponseWriter, r *http.Request) {
	if !s.requireManagement(w) {
		return
	}
	var input struct {
		Prompt             string `json:"prompt"`
		ReviewID           *int64 `json:"review_id,omitempty"`
		ExpectedReportHash string `json:"expected_report_hash,omitempty"`
		ReviewedBy         string `json:"reviewed_by,omitempty"`
		flagsmith.PolicyProposal
	}
	if !readJSON(w, r, &input, false) {
		return
	}
	reviewedBy := operatorID(r, input.ReviewedBy)
	expectedHash := strings.TrimSpace(input.ExpectedReportHash)

	s.mutations.Lock()
	defer s.mutations.Unlock()

	if input.ReviewID == nil && expectedHash == "" {
		report := s.simulate(w, r.Context(), input.Ops)
		if report == nil {
			return
		}
		deployment, result, _, _, ok := s.applyAndPersistReviewed(
			w, r, input.Prompt, input.PolicyProposal, report, "human_approved", "", nil, reviewedBy,
		)
		if !ok {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deployment": *deployment, "apply_result": result, "dry_run": report})
		return
	}

	if s.Store == nil {
		fail(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}

	var oldReview *db.PolicyReview
	ops := input.Ops
	prompt := input.Prompt
	summary := input.Summary
	rationale := input.Rationale

	if input.ReviewID != nil {
		rev, err := s.Store.GetPolicyReview(r.Context(), *input.ReviewID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			fail(w, http.StatusNotFound, "review not found")
			return
		case err != nil:
			fail(w, http.StatusInternalServerError, "review unavailable")
			return
		case rev.Status != "pending":
			fail(w, http.StatusConflict, fmt.Sprintf("review %d is already %s", rev.ID, rev.Status))
			return
		}
		if expectedHash != "" && expectedHash != rev.ReportHash {
			fail(w, http.StatusConflict, "expected_report_hash does not match the specified review")
			return
		}
		var reviewOps []flagsmith.PolicyOp
		if err := json.Unmarshal(rev.OpsJSON, &reviewOps); err != nil {
			fail(w, http.StatusInternalServerError, "cannot decode review operations")
			return
		}
		if len(ops) == 0 {
			ops = reviewOps
		} else {
			hInput, err1 := flagsmith.ReviewReportHash("", "", ops, &flagsmith.DryRunReport{})
			hReview, err2 := flagsmith.ReviewReportHash("", "", reviewOps, &flagsmith.DryRunReport{})
			if err1 != nil || err2 != nil || hInput != hReview {
				fail(w, http.StatusConflict, "ops do not match the specified review")
				return
			}
		}
		if prompt == "" {
			prompt = rev.Prompt
		}
		if summary == "" {
			summary = rev.Summary
		}
		if rationale == "" {
			rationale = rev.Rationale
		}
		oldReview = &rev
	}

	_, doc, runs, report := s.simulateWithInputs(w, r.Context(), ops)
	if report == nil {
		return
	}
	freshBaseline := flagsmith.BaselineRevisionHash(doc)
	freshTraceFP := flagsmith.TraceFingerprint(runs)
	freshHash, err := flagsmith.ReviewReportHash(freshBaseline, freshTraceFP, ops, report)
	if err != nil {
		fail(w, http.StatusInternalServerError, "cannot hash dry-run report")
		return
	}
	drifted := false
	if oldReview != nil {
		drifted = freshBaseline != oldReview.BaselineEnvRevision ||
			freshTraceFP != oldReview.TraceFingerprint ||
			freshHash != oldReview.ReportHash
	} else if expectedHash != "" && freshHash != expectedHash {
		drifted = true
	}
	if drifted {
		s.supersedeAndRespondDrift(w, r.Context(), oldReview, prompt, summary, rationale, ops, doc, runs, report)
		return
	}

	proposal := flagsmith.PolicyProposal{Summary: summary, Rationale: rationale, Ops: ops}
	deployment, result, approvedReview, publishDrifted, ok := s.applyAndPersistReviewed(
		w, r, prompt, proposal, report, "human_approved", freshBaseline, input.ReviewID, reviewedBy,
	)
	if publishDrifted {
		_, doc2, runs2, report2 := s.simulateWithInputs(w, r.Context(), ops)
		if report2 != nil {
			s.supersedeAndRespondDrift(w, r.Context(), oldReview, prompt, summary, rationale, ops, doc2, runs2, report2)
		}
		return
	}
	if !ok {
		return
	}
	resp := map[string]any{"deployment": *deployment, "apply_result": result, "dry_run": report}
	if approvedReview != nil {
		resp["review"] = *approvedReview
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) applyAndPersist(
	w http.ResponseWriter, r *http.Request, prompt string,
	proposal flagsmith.PolicyProposal, report *flagsmith.DryRunReport, approvalMode string,
) (*db.PolicyDeployment, *flagsmith.ApplyResult, bool) {
	deployment, result, _, _, ok := s.applyAndPersistReviewed(
		w, r, prompt, proposal, report, approvalMode, "", nil, "operator",
	)
	return deployment, result, ok
}

func (s *Server) undoApply(w http.ResponseWriter, r *http.Request, ops []flagsmith.PolicyOp, status int, message string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
	defer cancel()
	if _, err := s.Management.RevertOps(ctx, ops); err != nil {
		fail(w, status, message+" and Flagsmith recovery failed")
		return
	}
	if s.Poller != nil {
		_ = s.Poller.SyncNow(ctx)
	}
	fail(w, status, message+"; previous policy restored")
}

func (s *Server) revert(w http.ResponseWriter, r *http.Request) {
	if !s.requireManagement(w) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		fail(w, http.StatusBadRequest, "deployment id must be a positive integer")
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
	case deployment.Status == "rolled_back":
		fail(w, http.StatusConflict, "deployment already rolled back")
		return
	}
	var before []flagsmith.PolicyOp
	if err := json.Unmarshal(deployment.BeforeSnapshotJSON, &before); err != nil {
		fail(w, http.StatusInternalServerError, "cannot decode deployment snapshot")
		return
	}
	experimentChange := touchesExperiment(before)
	if experimentChange && s.experimentIsRunning(w) {
		return
	}
	if r.Context().Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 45*time.Second)
	defer cancel()
	result, err := s.Management.RevertOps(ctx, before)
	if err != nil {
		if result != nil {
			s.undoApply(w, r, result.BeforeOps, http.StatusBadGateway, "Flagsmith revert failed")
		} else {
			fail(w, http.StatusBadGateway, "Flagsmith revert failed")
		}
		return
	}
	if err := s.Store.MarkDeploymentRolledBack(ctx, id); err != nil {
		s.undoApply(w, r, result.BeforeOps, http.StatusInternalServerError, "could not record the revert")
		return
	}
	s.syncAndPublish(ctx, "policy_reverted", id, result)
	if experimentChange {
		s.publishExperimentUpdate(id)
	}
	deployment, err = s.Store.GetPolicyDeployment(ctx, id)
	if err != nil {
		fail(w, http.StatusInternalServerError, "policy reverted but could not load deployment")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deployment": deployment, "revert_result": result})
}

func (s *Server) syncAndPublish(ctx context.Context, event string, id int64, result *flagsmith.ApplyResult) {
	if s.Poller != nil {
		if err := s.Poller.SyncNow(ctx); err != nil {
			result.Synced = false
		}
	}
	if s.Broker != nil {
		s.Broker.Publish(mcp.Event{Type: event, DeploymentID: id})
	}
}

func (s *Server) demoStatus(w http.ResponseWriter, _ *http.Request) {
	status := runner.IdleStatus()
	if s.Runner != nil {
		status = s.Runner.Status()
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) runBatch(w http.ResponseWriter, r *http.Request) {
	var input struct {
		PaceMS *int `json:"pace_ms"`
	}
	if !readJSON(w, r, &input, true) {
		return
	}
	if s.Runner == nil {
		fail(w, http.StatusServiceUnavailable, runner.ErrUnavailable.Error())
		return
	}
	s.mutations.Lock()
	defer s.mutations.Unlock()

	status, err := s.Runner.StartBatch(input.PaceMS)
	switch {
	case errors.Is(err, runner.ErrActive):
		fail(w, http.StatusConflict, err.Error())
	case errors.Is(err, runner.ErrInvalidPace):
		fail(w, http.StatusBadRequest, err.Error())
	case err != nil:
		fail(w, http.StatusServiceUnavailable, err.Error())
	default:
		writeJSON(w, http.StatusAccepted, status)
	}
}

func (s *Server) controlBatch(action func(*runner.Runner) (runner.BatchStatus, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Runner == nil {
			fail(w, http.StatusServiceUnavailable, runner.ErrUnavailable.Error())
			return
		}
		status, err := action(s.Runner)
		if err != nil {
			fail(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, status)
	}
}

func (s *Server) reset(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ResetFlagsmith bool `json:"reset_flagsmith"`
	}
	if !readJSON(w, r, &input, true) || (input.ResetFlagsmith && !s.requireManagement(w)) {
		return
	}
	s.mutations.Lock()
	defer s.mutations.Unlock()

	if s.Runner != nil {
		s.Runner.Stop()
	}

	if s.ExperimentRunner != nil {
		s.ExperimentRunner.Stop()
	}
	ctx := r.Context()
	counts, err := seed.ResetDemo(ctx, s.Store)
	if err != nil {
		fail(w, http.StatusInternalServerError, "database reset failed")
		return
	}
	if s.ExperimentRunner != nil {
		s.ExperimentRunner.ResetStatus()
	}
	result := struct {
		Database  seed.Counts                   `json:"database"`
		Flagsmith *flagsmith.EnvironmentSummary `json:"flagsmith,omitempty"`
	}{Database: counts}
	if input.ResetFlagsmith {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer cancel()
		result.Flagsmith, err = s.Management.EnsureBaselineSchema(ctx)
		if err != nil {
			s.Broker.Publish(mcp.Event{Type: "demo_reset"})
			fail(w, http.StatusBadGateway, "database reset succeeded, but Flagsmith reset failed")
			return
		}
		if err := s.Poller.SyncNow(ctx); err != nil {
			s.Broker.Publish(mcp.Event{Type: "demo_reset"})
			fail(w, http.StatusBadGateway, "database and Flagsmith reset succeeded, but gateway sync failed")
			return
		}
	}
	s.Broker.Publish(mcp.Event{Type: "demo_reset"})
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) requireManagement(w http.ResponseWriter) bool {
	if s.Management != nil {
		return true
	}
	fail(w, http.StatusServiceUnavailable, "configure FLAGSMITH_ORG_API_KEY to manage policies")
	return false
}

func readJSON(w http.ResponseWriter, r *http.Request, dest any, optional bool) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	var body json.RawMessage
	err := decoder.Decode(&body)
	if optional && errors.Is(err, io.EOF) {
		return true
	}
	if err == nil && len(body) > 0 && body[0] == '{' {
		var extra json.RawMessage
		if errors.Is(decoder.Decode(&extra), io.EOF) {
			fields := json.NewDecoder(bytes.NewReader(body))
			fields.DisallowUnknownFields()
			if fields.Decode(dest) == nil {
				return true
			}
		}
	}
	fail(w, http.StatusBadRequest, "expected a valid JSON object")
	return false
}

func fail(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")
		switch origin := r.Header.Get("Origin"); {
		case origin == "http://localhost:5173" || origin == "http://127.0.0.1:5173":
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, MCP-Protocol-Version, MCP-Session-Id, Last-Event-ID, X-Operator-Id")
		case origin == "" || origin == "http://"+r.Host || origin == "https://"+r.Host:
		default:
			if strings.HasPrefix(r.URL.Path, "/api/") && r.Method != http.MethodGet {
				fail(w, http.StatusForbidden, "origin is not allowed")
				return
			}
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
