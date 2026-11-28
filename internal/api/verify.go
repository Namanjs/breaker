package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
	"github.com/jackc/pgx/v5"
)

func (s *Server) verifyDeployment(w http.ResponseWriter, r *http.Request) {
	if s.Store == nil {
		fail(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		fail(w, http.StatusBadRequest, "deployment id must be a positive integer")
		return
	}

	deployment, err := s.Store.GetPolicyDeployment(r.Context(), id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		fail(w, http.StatusNotFound, "deployment not found")
		return
	case err != nil:
		fail(w, http.StatusInternalServerError, "deployment unavailable")
		return
	}

	var ops []flagsmith.PolicyOp
	if err := json.Unmarshal(deployment.OpsJSON, &ops); err != nil {
		fail(w, http.StatusInternalServerError, "cannot decode deployment operations")
		return
	}

	raw, doc, err := s.Edge.FetchEnvironmentDocument(r.Context())
	if err != nil {
		fail(w, http.StatusBadGateway, "Flagsmith state unavailable")
		return
	}

	evalRaw := raw
	if deployment.Status != "applied" || (deployment.EffectivePolicyRevision != "" && flagsmith.BaselineRevisionHash(doc) != deployment.EffectivePolicyRevision) {
		if patched, patchErr := flagsmith.PatchEnvironmentDocument(raw, ops); patchErr == nil {
			evalRaw = patched
		}
	}

	observed, err := s.Store.ListLiveCallsSince(r.Context(), deployment.CreatedAt, db.MaxReplayCalls)
	if err != nil {
		fail(w, http.StatusInternalServerError, "post-deployment calls unavailable")
		return
	}

	verification, err := flagsmith.VerifyDeployment(r.Context(), evalRaw, deployment, ops, observed)
	if err != nil {
		fail(w, http.StatusInternalServerError, "deployment verification failed")
		return
	}
	writeJSON(w, http.StatusOK, verification)
}
