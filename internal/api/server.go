package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Namanjs/breaker/internal/config"
	"github.com/Namanjs/breaker/internal/copilot"
	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
	"github.com/Namanjs/breaker/internal/llm"
	"github.com/Namanjs/breaker/internal/mcp"
	"github.com/Namanjs/breaker/internal/runner"
	"github.com/jackc/pgx/v5"
)

type Server struct {
	Store          *db.Store
	Edge           *flagsmith.EdgeClient
	Management     *flagsmith.ManagementClient
	Assistant      *copilot.RuleAssistant
	Broker         *SSEBroker
	Runner         *runner.Runner
	Gateway        http.Handler
	Poller         interface{ SyncNow(context.Context) error }
	CORSOrigins    []string
	OperatorTokens []config.OperatorCredential
	ProtectedTools []string
	ToolCatalog    func() []mcp.ToolInfo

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
	mux.HandleFunc("GET /api/deployments", s.deployments)
	mux.HandleFunc("GET /api/deployments/{id}/verify", s.verifyDeployment)
	mux.HandleFunc("POST /api/deployments/{id}/reconcile", s.reconcileDeployment)
	mux.HandleFunc("GET /api/reviews", s.listReviews)
	mux.HandleFunc("POST /api/reviews", s.createReview)
	mux.HandleFunc("POST /api/dry-run", s.dryRun)
	mux.HandleFunc("GET /api/reviews/{id}", s.getReview)
	mux.HandleFunc("POST /api/reviews/{id}/approve", s.approveReview)
	mux.HandleFunc("POST /api/assistant/draft", s.draft)
	mux.HandleFunc("POST /api/policies/{id}/revert", s.revert)
	mux.HandleFunc("GET /api/demo/status", s.demoStatus)
	mux.HandleFunc("POST /api/demo/run-batch", s.runBatch)
	mux.HandleFunc("POST /api/demo/pause", s.controlBatch((*runner.Runner).Pause))
	mux.HandleFunc("POST /api/demo/resume", s.controlBatch((*runner.Runner).Resume))
	mux.HandleFunc("POST /api/demo/stop", s.controlBatch(func(r *runner.Runner) (runner.BatchStatus, error) {
		return r.Stop(), nil
	}))
	return s.cors(s.authenticateOperator(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	})))
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	_, doc, err := s.Edge.FetchEnvironmentDocument(r.Context())
	if err != nil {
		fail(w, http.StatusBadGateway, "Flagsmith state unavailable")
		return
	}
	tools := []mcp.ToolInfo{}
	if s.ToolCatalog != nil {
		tools = append(tools, s.ToolCatalog()...)
	}
	writeJSON(w, http.StatusOK, struct {
		*flagsmith.EnvironmentSummary
		Tools []mcp.ToolInfo `json:"tools"`
	}{doc.Summary(), tools})
}

func (s *Server) traces(w http.ResponseWriter, r *http.Request) {
	limit := db.MaxReplayRuns
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed < 1 {
			fail(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		if parsed < limit {
			limit = parsed
		}
	}
	runs, err := s.Store.ListRecentRunsWithCalls(r.Context(), r.URL.Query().Get("source"), limit)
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
	Proposal           flagsmith.PolicyProposal      `json:"proposal"`
	DryRun             *flagsmith.DryRunReport       `json:"dry_run"`
	EnvironmentSummary *flagsmith.EnvironmentSummary `json:"environment"`
	Checks             []flagsmith.GuardCheck        `json:"checks"`
	Review             *db.PolicyReview              `json:"review,omitempty"`
}

func (s *Server) draft(w http.ResponseWriter, r *http.Request) {
	if !s.requireOperatorRole(w, r, config.OperatorRoleAuthor) {
		return
	}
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
	var readOnlyTools []string
	if s.ToolCatalog != nil {
		catalog := s.ToolCatalog()
		if len(input.Tools) == 0 && len(catalog) > 0 {
			input.Tools = make([]copilot.ToolCatalogEntry, 0, len(catalog))
			for _, tool := range catalog {
				input.Tools = append(input.Tools, copilot.ToolCatalogEntry{
					Name:         tool.Name,
					Description:  tool.Description,
					ReadOnlyHint: tool.ReadOnlyHint,
					InputSchema:  tool.InputSchema,
				})
			}
		}
		for _, tool := range catalog {
			if tool.ReadOnlyHint {
				readOnlyTools = append(readOnlyTools, tool.Name)
			}
		}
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
			prompt = fmt.Sprintf("Review incident call #%d", *input.IncidentCallID)
		}
		var review *db.PolicyReview
		if s.Store != nil && !input.PreviewOnly {
			proposedBy, authorAuthed := authenticatedAuthor(r)
			review, err = buildAndPersistReview(
				r.Context(), s.Store, prompt, result.Proposal.Summary, result.Proposal.Rationale,
				result.Proposal.Ops, doc, runs, result.DryRun, proposedBy, authorAuthed,
			)
			if err != nil {
				fail(w, http.StatusInternalServerError, "could not persist policy review")
				return
			}
		}
		guardOpts := flagsmith.GuardOptions{
			ProtectedTools: s.ProtectedTools,
			ReadOnlyTools:  readOnlyTools,
		}
		resp := draftResponse{
			Proposal:           result.Proposal,
			DryRun:             result.DryRun,
			EnvironmentSummary: result.EnvironmentSummary,
			Checks:             flagsmith.EvaluateReviewChecks(result.DryRun, result.Proposal.Ops, input.IncidentCallID, guardOpts),
			Review:             review,
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

// dryRun evaluates proposed operations without writing reviews or remote flags.
func (s *Server) dryRun(w http.ResponseWriter, r *http.Request) {
	if s.Store == nil || s.Edge == nil {
		fail(w, http.StatusServiceUnavailable, "simulation dependencies unavailable")
		return
	}
	var input struct {
		Ops []flagsmith.PolicyOp `json:"ops"`
	}
	if !readJSON(w, r, &input, false) {
		return
	}
	_, _, _, report := s.simulateWithInputs(w, r.Context(), input.Ops)
	if report != nil {
		writeJSON(w, http.StatusOK, report)
	}
}

func (s *Server) replayInputs(w http.ResponseWriter, ctx context.Context) ([]byte, *flagsmith.EnvironmentDocument, []db.RunWithCalls) {
	raw, doc, err := s.Edge.FetchEnvironmentDocument(ctx)
	if err != nil {
		fail(w, http.StatusBadGateway, "Flagsmith state unavailable")
		return nil, nil, nil
	}
	runs, err := s.Store.ListRecentRunsWithCalls(ctx, "", db.MaxReplayRuns)
	if err != nil {
		fail(w, http.StatusInternalServerError, "traces unavailable")
		return nil, nil, nil
	}
	return raw, doc, nonEmptyRuns(runs)
}

func (s *Server) replayFrozenInputs(w http.ResponseWriter, ctx context.Context, callIDs []int64) ([]byte, *flagsmith.EnvironmentDocument, []db.RunWithCalls) {
	raw, doc, err := s.Edge.FetchEnvironmentDocument(ctx)
	if err != nil {
		fail(w, http.StatusBadGateway, "Flagsmith state unavailable")
		return nil, nil, nil
	}
	runs, err := s.Store.ListRunsByCallIDs(ctx, callIDs)
	if err != nil {
		fail(w, http.StatusInternalServerError, "traces unavailable")
		return nil, nil, nil
	}
	return raw, doc, runs
}

func nonEmptyRuns(runs []db.RunWithCalls) []db.RunWithCalls {
	filtered := make([]db.RunWithCalls, 0, len(runs))
	for _, run := range runs {
		if len(run.Calls) > 0 {
			filtered = append(filtered, run)
		}
	}
	return filtered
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
	if !s.requireOperatorRole(w, r, config.OperatorRoleApprover) {
		return
	}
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
	case deployment.Status != "applied":
		fail(w, http.StatusConflict, fmt.Sprintf("deployment status %q cannot be rolled back", deployment.Status))
		return
	}
	overlaps, err := s.Store.HasNewerAppliedPolicyOverlap(r.Context(), id)
	if err != nil {
		fail(w, http.StatusInternalServerError, "could not check overlapping deployments")
		return
	}
	if overlaps {
		fail(w, http.StatusConflict, "a newer applied deployment changed the same policy target")
		return
	}
	var ops []flagsmith.PolicyOp
	if err := json.Unmarshal(deployment.OpsJSON, &ops); err != nil {
		fail(w, http.StatusInternalServerError, "cannot decode deployment operations")
		return
	}
	var before []flagsmith.PolicyOp
	if err := json.Unmarshal(deployment.BeforeSnapshotJSON, &before); err != nil {
		fail(w, http.StatusInternalServerError, "cannot decode deployment snapshot")
		return
	}
	if r.Context().Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 45*time.Second)
	defer cancel()
	result, err := s.Management.RevertReviewedOps(ctx, ops, before, deployment.DeployedEnvJSON)
	if errors.Is(err, flagsmith.ErrRevertDrifted) {
		fail(w, http.StatusConflict, err.Error())
		return
	}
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
	if !s.requireOperatorRole(w, r, config.OperatorRoleAuthor) {
		return
	}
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
		if !s.requireOperatorRole(w, r, config.OperatorRoleAuthor) {
			return
		}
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

func (s *Server) authenticateOperator(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(s.OperatorTokens) == 0 || (r.URL.Path != "/api" && !strings.HasPrefix(r.URL.Path, "/api/")) {
			next.ServeHTTP(w, r)
			return
		}
		token, ok := bearerToken(r.Header.Get("Authorization"))
		if !ok {
			unauthorizedOperator(w)
			return
		}
		var matchedID, matchedRole string
		matched := false
		for _, cred := range s.OperatorTokens {
			if cred.Token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(cred.Token)) == 1 {
				matched = true
				matchedID = strings.TrimSpace(cred.OperatorID)
				matchedRole = strings.ToLower(strings.TrimSpace(cred.Role))
			}
		}
		if !matched || matchedID == "" || !config.ValidOperatorRole(matchedRole) {
			unauthorizedOperator(w)
			return
		}
		ctx := context.WithValue(r.Context(), operatorContextKey{}, authenticatedOperator{
			ID:   matchedID,
			Role: matchedRole,
		})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) requireOperatorRole(w http.ResponseWriter, r *http.Request, wantRole string) bool {
	if len(s.OperatorTokens) == 0 {
		return true
	}
	op, ok := r.Context().Value(operatorContextKey{}).(authenticatedOperator)
	if !ok || op.ID == "" || !config.ValidOperatorRole(op.Role) {
		unauthorizedOperator(w)
		return false
	}
	if op.Role != wantRole {
		fail(w, http.StatusForbidden, fmt.Sprintf("operator role %q required", wantRole))
		return false
	}
	return true
}

func bearerToken(header string) (string, bool) {
	scheme, token, found := strings.Cut(strings.TrimSpace(header), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", false
	}
	return token, true
}

func unauthorizedOperator(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	fail(w, http.StatusUnauthorized, "operator authentication required")
}

func (s *Server) cors(next http.Handler) http.Handler {
	allowed := make(map[string]struct{}, len(s.CORSOrigins))
	for _, origin := range s.CORSOrigins {
		if trimmed := strings.TrimSpace(origin); trimmed != "" {
			allowed[trimmed] = struct{}{}
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")
		origin := r.Header.Get("Origin")
		_, isAllowed := allowed[origin]
		switch {
		case origin != "" && isAllowed:
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, MCP-Protocol-Version, MCP-Session-Id, Last-Event-ID, X-Operator-Id")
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
