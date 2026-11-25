package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strings"

	"github.com/Namanjs/breaker/internal/db"
	"github.com/jackc/pgx/v5"
)

type CallContext struct {
	RunID       string
	TicketID    string
	OrderID     string
	AgentID     string
	Env         string
	ExtraTraits map[string]any
}

type callContextKey struct{}

func callContextFromHeaders(headers http.Header) CallContext {
	meta := CallContext{
		RunID:       headers.Get("X-Run-Id"),
		TicketID:    headers.Get("X-Ticket-Id"),
		OrderID:     headers.Get("X-Order-Id"),
		AgentID:     headers.Get("X-Agent-Id"),
		Env:         headers.Get("X-Env"),
		ExtraTraits: make(map[string]any),
	}
	if meta.AgentID == "" {
		meta.AgentID = "support-bot"
	}
	if meta.Env == "" {
		meta.Env = "prod"
	}
	for name, values := range headers {
		if key, ok := strings.CutPrefix(strings.ToLower(name), "x-trait-"); ok && key != "" && len(values) > 0 {
			meta.ExtraTraits[strings.ReplaceAll(key, "-", "_")] = values[0]
		}
	}
	return meta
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
	if amount, ok := numeric(args["amount"]); ok {
		traits["order_amount"] = amount
	}
	return traits, nil
}

type OrderTraitResolver struct {
	Store *db.Store
}

func (r OrderTraitResolver) Resolve(ctx context.Context, meta CallContext, _ string, args map[string]any) (map[string]any, error) {
	id := orderID(meta, args)
	if id == "" {
		return nil, nil
	}
	order, err := r.Store.GetOrder(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		// The upstream tool owns the missing-order error.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	amount, ok := numeric(args["amount"])
	if !ok {
		amount = order.Amount
	}
	return map[string]any{"customer_tier": order.CustomerTier, "order_amount": amount}, nil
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

func orderID(meta CallContext, args map[string]any) string {
	if id, _ := args["order_id"].(string); id != "" {
		return id
	}
	return meta.OrderID
}

func numeric(value any) (float64, bool) {
	switch number := value.(type) {
	case float64:
		return number, true
	case json.Number:
		f, err := number.Float64()
		return f, err == nil
	case int:
		return float64(number), true
	default:
		return 0, false
	}
}
