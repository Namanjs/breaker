package mcp

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"github.com/Namanjs/breaker/internal/config"
	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
	"github.com/jackc/pgx/v5"
)

type CallContext struct {
	RunID          string
	TaskID         string
	RecordID       string
	AgentID        string
	Env            string
	DependencyKind string
	DependsOnStep  *int
	ExtraTraits    map[string]any
}

func callContextFromHeaders(headers http.Header) CallContext {
	meta := CallContext{
		RunID:       headers.Get("X-Run-Id"),
		TaskID:      headers.Get("X-Task-Id"),
		RecordID:    headers.Get("X-Record-Id"),
		AgentID:     headers.Get("X-Agent-Id"),
		Env:         headers.Get("X-Env"),
		ExtraTraits: make(map[string]any),
	}
	if meta.TaskID == "" {
		meta.TaskID = headers.Get("X-Ticket-Id")
	}
	if meta.RecordID == "" {
		meta.RecordID = headers.Get("X-Order-Id")
	}
	if meta.AgentID == "" {
		meta.AgentID = "finance-bot"
	}
	if meta.Env == "" {
		meta.Env = "prod"
	}
	switch strings.ToLower(strings.TrimSpace(headers.Get("X-Dependency-Kind"))) {
	case "dependent", "independent", "unknown":
		meta.DependencyKind = strings.ToLower(strings.TrimSpace(headers.Get("X-Dependency-Kind")))
	}
	if rawStep := strings.TrimSpace(headers.Get("X-Depends-On-Step")); rawStep != "" {
		if step, err := strconv.Atoi(rawStep); err == nil && step > 0 {
			meta.DependsOnStep = &step
		}
	}
	for name, values := range headers {
		if key, ok := strings.CutPrefix(strings.ToLower(name), "x-trait-"); ok && key != "" && len(values) > 0 {
			meta.ExtraTraits[strings.ReplaceAll(key, "-", "_")] = values[0]
		}
	}
	return meta
}

// applyCredential enforces the server-side trust boundary for a verified client token.
func (meta *CallContext) applyCredential(cred config.ClientCredential) {
	meta.AgentID = cred.AgentID
	// Strip privileged client-supplied trait headers so callers cannot self-elevate.
	delete(meta.ExtraTraits, "account_tier")
	delete(meta.ExtraTraits, flagsmith.ExperimentCohortTrait)
	maps.Copy(meta.ExtraTraits, cred.TrustedTraits)
	if cred.AccountTier != "" {
		meta.ExtraTraits["account_tier"] = cred.AccountTier
	}
}

func envAllowed(env string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	normalized := strings.ToLower(strings.TrimSpace(env))
	for _, candidate := range allowed {
		if strings.ToLower(strings.TrimSpace(candidate)) == normalized {
			return true
		}
	}
	return false
}

func (meta CallContext) inTransferExperiment() bool {
	return meta.ExtraTraits[flagsmith.ExperimentCohortTrait] == flagsmith.ExperimentTransferCohort
}

type TraitResolver interface {
	Resolve(ctx context.Context, meta CallContext, toolName string, args map[string]any) (map[string]any, error)
}

type HeaderAndArgResolver struct{}

func (HeaderAndArgResolver) Resolve(_ context.Context, meta CallContext, _ string, args map[string]any) (map[string]any, error) {
	traits := make(map[string]any, len(meta.ExtraTraits)+3)
	maps.Copy(traits, meta.ExtraTraits)
	traits["agent_id"] = meta.AgentID
	traits["env"] = meta.Env
	if argEnv, ok := args["env"].(string); ok && strings.TrimSpace(argEnv) != "" {
		traits["env"] = strings.TrimSpace(argEnv)
	}
	if amount, ok := flagsmith.Numeric(args["amount"]); ok {
		traits["amount"] = amount
	}
	return traits, nil
}

type RecordTraitResolver struct {
	Store *db.Store
}

func (r RecordTraitResolver) Resolve(ctx context.Context, meta CallContext, _ string, args map[string]any) (map[string]any, error) {
	id := recordID(meta, args)
	if id == "" {
		return nil, nil
	}
	record, err := r.Store.GetRecord(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		// The upstream tool owns the missing-record error.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	amount, ok := flagsmith.Numeric(args["amount"])
	if !ok {
		amount = record.Amount
	}
	return map[string]any{"account_tier": record.Tier, "env": record.Env, "resource_kind": record.Kind, "amount": amount}, nil
}

type CompositeTraitResolver []TraitResolver

func (c CompositeTraitResolver) Resolve(ctx context.Context, meta CallContext, toolName string, args map[string]any) (map[string]any, error) {
	traits := make(map[string]any)
	for _, resolver := range c {
		resolved, err := resolver.Resolve(ctx, meta, toolName, args)
		if err != nil {
			return traits, err
		}
		maps.Copy(traits, resolved)
	}
	return traits, nil
}

func recordID(meta CallContext, args map[string]any) string {
	if id, _ := args["record_id"].(string); id != "" {
		return id
	}
	return meta.RecordID
}
