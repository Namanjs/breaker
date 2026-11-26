package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/Namanjs/breaker/internal/experiments"
	"github.com/Namanjs/breaker/internal/flagsmith"
	"github.com/Namanjs/breaker/internal/mcp"
)

func (s *Server) experimentStatus() experiments.RunStatus {
	if s.ExperimentRunner == nil {
		return experiments.IdleStatus()
	}
	return s.ExperimentRunner.Status()
}

func (s *Server) experimentOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	raw, doc, mainRuns := s.replayInputs(w, ctx)
	if doc == nil {
		return
	}
	expRuns, err := s.Store.ListRunsWithCalls(ctx, "experiment")
	if err != nil {
		fail(w, http.StatusInternalServerError, "experiment traces unavailable")
		return
	}
	summary := doc.Summary()
	offline, err := flagsmith.SimulateExperimentVariants(ctx, raw, mainRuns)
	if err != nil {
		fail(w, http.StatusBadGateway, "experiment dry-run simulation failed")
		return
	}
	variants := experiments.ComputeMetrics(summary, expRuns)
	winner, reason := experiments.RecommendWinner(variants, offline)
	writeJSON(w, http.StatusOK, map[string]any{
		"flag_name": flagsmith.ExperimentTransferFlag, "enabled": summary.Flags[flagsmith.ExperimentTransferFlag].Enabled,
		"traffic_mode": "synthetic", "traffic_label": "Synthetic identities via live /mcp + Flagsmith Edge",
		"run_status": s.experimentStatus(), "total_experiment_runs": len(expRuns), "variants": variants,
		"offline_comparison": offline, "recommended_winner": winner, "recommendation_reason": reason,
	})
}

func (s *Server) runExperiment(w http.ResponseWriter, r *http.Request) {
	if s.ExperimentRunner == nil {
		fail(w, http.StatusServiceUnavailable, experiments.ErrUnavailable.Error())
		return
	}
	s.mutations.Lock()
	defer s.mutations.Unlock()
	if s.experimentIsRunning(w) {
		return
	}
	_, doc, err := s.Edge.FetchEnvironmentDocument(r.Context())
	if err != nil {
		fail(w, http.StatusBadGateway, "Flagsmith state unavailable")
		return
	}
	summary := doc.Summary()
	if !summary.Flags[flagsmith.ExperimentTransferFlag].Enabled {
		fail(w, http.StatusConflict, "experiment_transfer_policy is currently OFF in Flagsmith")
		return
	}
	if summary.ToolHidden("transfer_funds") {
		fail(w, http.StatusConflict, "tool_transfer_funds is currently OFF in Flagsmith; re-enable it or reset the demo first")
		return
	}
	if s.Poller != nil {
		if err := s.Poller.SyncNow(r.Context()); err != nil {
			fail(w, http.StatusBadGateway, "gateway sync failed")
			return
		}
	}
	status, err := s.ExperimentRunner.Start()
	switch {
	case errors.Is(err, experiments.ErrActive):
		fail(w, http.StatusConflict, err.Error())
	case err != nil:
		fail(w, http.StatusServiceUnavailable, err.Error())
	default:
		writeJSON(w, http.StatusAccepted, map[string]any{"run_status": status})
	}
}

func (s *Server) promoteExperiment(w http.ResponseWriter, r *http.Request) {
	if !s.requireManagement(w) {
		return
	}
	var input struct {
		VariantName string `json:"variant_name"`
	}
	if !readJSON(w, r, &input, false) {
		return
	}
	s.mutations.Lock()
	defer s.mutations.Unlock()
	if s.experimentIsRunning(w) {
		return
	}

	ctx := r.Context()
	raw, doc, mainRuns := s.replayInputs(w, ctx)
	if doc == nil {
		return
	}
	variants := doc.Summary().ExperimentVariants
	i := slices.IndexFunc(variants, func(variant flagsmith.ExperimentVariantSummary) bool {
		return variant.VariantName == input.VariantName
	})
	if i < 0 {
		fail(w, http.StatusBadRequest, "unknown experiment variant")
		return
	}
	policy := variants[i].Policy
	transferConfig, err := json.Marshal(flagsmith.ToolPolicyConfig{
		MaxAmount: policy.MaxAmount, FallbackMessage: policy.FallbackMessage,
	})
	if err != nil {
		fail(w, http.StatusBadGateway, "invalid experiment transfer configuration")
		return
	}
	ops := []flagsmith.PolicyOp{{
		Type: flagsmith.UpsertSegmentOverride, FeatureName: "policy_transfer_funds", SegmentName: "standard_accounts",
		Priority: 1, Enabled: true, RemoteConfig: transferConfig,
	}}
	if cap := policy.MaxActionsPerRun; cap != nil && *cap > 0 {
		config, _ := json.Marshal(flagsmith.AgentGuardrailsConfig{MaxActionsPerRun: *cap})
		ops = append(ops, flagsmith.PolicyOp{
			Type: flagsmith.SetEnvironmentDefault, FeatureName: "agent_guardrails", Enabled: true, RemoteConfig: config,
		})
	}
	ops = append(ops, flagsmith.PolicyOp{
		Type: flagsmith.SetEnvironmentDefault, FeatureName: flagsmith.ExperimentTransferFlag, Enabled: false,
	})
	report := simulateInputs(w, ctx, raw, doc, mainRuns, ops)
	if report == nil {
		return
	}

	prompt := "Promote experiment variant " + input.VariantName
	proposal := flagsmith.PolicyProposal{
		Summary: prompt, Rationale: "Apply the selected transfer policy and stop assigning experiment variants.", Ops: ops,
	}
	deployment, result, ok := s.applyAndPersist(w, r, prompt, proposal, report, "human_approved")
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"promoted_variant": input.VariantName, "deployment": deployment, "apply_result": result, "dry_run": report,
	})
}

func touchesExperiment(ops []flagsmith.PolicyOp) bool {
	return slices.ContainsFunc(ops, func(op flagsmith.PolicyOp) bool {
		return op.FeatureName == flagsmith.ExperimentTransferFlag
	})
}

func (s *Server) experimentIsRunning(w http.ResponseWriter) bool {
	if s.experimentStatus().State == "running" {
		fail(w, http.StatusConflict, experiments.ErrActive.Error())
		return true
	}
	return false
}

func (s *Server) publishExperimentUpdate(id int64) {
	if s.Broker != nil {
		s.Broker.Publish(mcp.Event{Type: "experiment_updated", DeploymentID: id, ExperimentStatus: s.experimentStatus()})
	}
}
