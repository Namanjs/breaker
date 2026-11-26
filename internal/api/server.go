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
	webui "github.com/Namanjs/breaker/web"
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
	console := webui.Handler()
	return cors(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern != "" {
			mux.ServeHTTP(w, r)
			return
		}
		switch {
		case r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/"):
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
		case strings.HasPrefix(r.URL.Path, "/mcp/") || r.URL.Path == "/healthz":
			mux.ServeHTTP(w, r)
		default:
			console.ServeHTTP(w, r)
		}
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
		assessment := flagsmith.EvaluateAutoApproveGuard(doc, result.DryRun, result.Proposal.Ops, input.IncidentCallID)
		resp := draftResponse{
			Proposal:           result.Proposal,
			DryRun:             result.DryRun,
			EnvironmentSummary: result.EnvironmentSummary,
			AutoApprove:        assessment,
			AutoApplied:        false,
		}
		if assessment.FlagEnabled && assessment.Eligible {
			if s.Management == nil {
				resp.AutoApprove.Mode = "human_required"
				resp.AutoApprove.Reasons = append(resp.AutoApprove.Reasons, "FLAGSMITH_ORG_API_KEY is not configured; cannot auto-apply")
			} else {
				prompt := strings.TrimSpace(input.Prompt)
				if prompt == "" && input.IncidentCallID != nil {
					prompt = fmt.Sprintf("Auto-guard incident call #%d", *input.IncidentCallID)
				}
				s.mutations.Lock()
				deployment, applyResult, ok := s.applyAndPersist(w, r, prompt, result.Proposal, result.DryRun, "autonomous_guard")
				s.mutations.Unlock()
				if !ok {
					return
				}
				resp.AutoApplied = true
				resp.Deployment = deployment
				resp.ApplyResult = applyResult
			}
		}
		writeJSON(w, http.StatusOK, resp)
	}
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
	raw, doc, runs := s.replayInputs(w, ctx)
	if doc == nil {
		return nil
	}
	return simulateInputs(w, ctx, raw, doc, runs, ops)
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

func (s *Server) dryRun(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Ops []flagsmith.PolicyOp `json:"ops"`
	}
	if readJSON(w, r, &input, false) {
		if report := s.simulate(w, r.Context(), input.Ops); report != nil {
			writeJSON(w, http.StatusOK, report)
		}
	}
}

func (s *Server) apply(w http.ResponseWriter, r *http.Request) {
	if !s.requireManagement(w) {
		return
	}
	var input struct {
		Prompt string `json:"prompt"`
		flagsmith.PolicyProposal
	}
	if !readJSON(w, r, &input, false) {
		return
	}
	s.mutations.Lock()
	defer s.mutations.Unlock()

	report := s.simulate(w, r.Context(), input.Ops)
	if report == nil {
		return
	}
	deployment, result, ok := s.applyAndPersist(w, r, input.Prompt, input.PolicyProposal, report, "human_approved")
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deployment": *deployment, "apply_result": result, "dry_run": report})
}

func (s *Server) applyAndPersist(
	w http.ResponseWriter, r *http.Request, prompt string,
	proposal flagsmith.PolicyProposal, report *flagsmith.DryRunReport, approvalMode string,
) (*db.PolicyDeployment, *flagsmith.ApplyResult, bool) {
	experimentChange := touchesExperiment(proposal.Ops)
	if experimentChange && s.experimentIsRunning(w) {
		return nil, nil, false
	}
	opsJSON, err := json.Marshal(proposal.Ops)
	if err != nil {
		fail(w, http.StatusBadRequest, "cannot encode policy operations")
		return nil, nil, false
	}
	reportJSON, err := json.Marshal(report)
	if err != nil {
		fail(w, http.StatusInternalServerError, "cannot encode dry-run report")
		return nil, nil, false
	}
	if r.Context().Err() != nil {
		return nil, nil, false
	}
	// Finish tracking the write even if the browser disconnects.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 45*time.Second)
	defer cancel()
	result, err := s.Management.ApplyOps(ctx, proposal.Ops)
	if err != nil {
		if result != nil {
			s.undoApply(w, r, result.BeforeOps, http.StatusBadGateway, "Flagsmith apply failed")
		} else {
			fail(w, http.StatusBadGateway, "Flagsmith apply failed")
		}
		return nil, nil, false
	}
	before, err := json.Marshal(result.BeforeOps)
	if err != nil {
		s.undoApply(w, r, result.BeforeOps, http.StatusInternalServerError, "cannot encode policy snapshot")
		return nil, nil, false
	}
	deployment := db.PolicyDeployment{
		Prompt: prompt, Summary: proposal.Summary, Rationale: proposal.Rationale,
		OpsJSON: opsJSON, BeforeSnapshotJSON: before, WhatIfSummaryJSON: reportJSON,
		Status: "applied", ApprovalMode: approvalMode,
	}
	id, err := s.Store.InsertPolicyDeployment(ctx, deployment)
	if err != nil {
		s.undoApply(w, r, result.BeforeOps, http.StatusInternalServerError, "could not record deployment")
		return nil, nil, false
	}
	s.syncAndPublish(ctx, "policy_applied", id, result)
	if experimentChange {
		s.publishExperimentUpdate(id)
	}
	deployment, err = s.Store.GetPolicyDeployment(ctx, id)
	if err != nil {
		fail(w, http.StatusInternalServerError, "policy applied but could not load deployment "+strconv.FormatInt(id, 10))
		return nil, nil, false
	}
	return &deployment, result, true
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
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, MCP-Protocol-Version, MCP-Session-Id, Last-Event-ID")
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
