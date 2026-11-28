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
	case deployment.Status == "publishing" || deployment.Status == "failed":
		fail(w, http.StatusConflict, "deployment is "+deployment.Status+" and cannot be verified")
		return
	}

	var ops []flagsmith.PolicyOp
	if err := json.Unmarshal(deployment.OpsJSON, &ops); err != nil {
		fail(w, http.StatusInternalServerError, "cannot decode deployment operations")
		return
	}

	var evalRaw []byte
	if len(deployment.DeployedEnvJSON) > 0 {
		evalRaw = deployment.DeployedEnvJSON
	} else if deployment.EffectivePolicyRevision != "" {
		raw, doc, err := s.Edge.FetchEnvironmentDocument(r.Context())
		if err != nil {
			fail(w, http.StatusBadGateway, "Flagsmith state unavailable")
			return
		}
		if flagsmith.BaselineRevisionHash(doc) == deployment.EffectivePolicyRevision {
			evalRaw = raw
		}
	}

	var observed []db.ObservedCall
	truncated := false
	if deployment.EffectivePolicyRevision != "" {
		since := deployment.CreatedAt
		if deployment.PublishedAt != nil {
			since = *deployment.PublishedAt
		}
		observed, err = s.Store.ListLiveCallsByRevisionSince(r.Context(), since,
			deployment.EffectivePolicyRevision, db.MaxReplayCalls+1)
		if err != nil {
			fail(w, http.StatusInternalServerError, "post-deployment calls unavailable")
			return
		}
		if len(observed) > db.MaxReplayCalls {
			truncated = true
			observed = observed[:db.MaxReplayCalls]
		}
	}

	verification, err := flagsmith.VerifyDeployment(r.Context(), evalRaw, deployment, ops, observed)
	if err != nil {
		fail(w, http.StatusInternalServerError, "deployment verification failed")
		return
	}
	verification.Truncated = truncated
	writeJSON(w, http.StatusOK, verification)
}
