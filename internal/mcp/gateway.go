package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	flagsmithSDK "github.com/Flagsmith/flagsmith-go-client/v5"
	"github.com/Namanjs/breaker/internal/config"
	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
	"github.com/kballard/go-shellquote"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type ToolVisibilityChange struct {
	ToolName string `json:"tool_name"`
	Enabled  bool   `json:"enabled"`
	FlagName string `json:"flag_name"`
}

type Event struct {
	Type              string                 `json:"type"`
	ToolCall          *db.ToolCall           `json:"tool_call,omitempty"`
	UpdatedAt         string                 `json:"updated_at,omitempty"`
	VisibilityChanges []ToolVisibilityChange `json:"visibility_changes,omitempty"`
}

type Gateway struct {
	store    *db.Store
	edge     *flagsmith.EdgeClient
	resolver TraitResolver
	onEvent  func(Event)
	upstream *sdk.ClientSession
	server   *sdk.Server
	handler  http.Handler
	tools    map[string]*sdk.Tool
	names    []string

	mu              sync.Mutex
	hidden          map[string]bool
	summary         *flagsmith.EnvironmentSummary
	offline         *flagsmithSDK.Client
	offlineDocument []byte
}

func NewGateway(ctx context.Context, cfg config.Config, store *db.Store, edge *flagsmith.EdgeClient, resolver TraitResolver, onEvent func(Event)) (*Gateway, error) {
	command := []string{os.Args[0], "store-mcp"}
	if strings.TrimSpace(cfg.UpstreamCmd) != "" {
		var err error
		command, err = shellquote.Split(cfg.UpstreamCmd)
		if err != nil || len(command) == 0 || command[0] == "" {
			return nil, errors.New("UPSTREAM_CMD must be an executable followed by optional quoted arguments")
		}
	}

	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stderr = os.Stderr
	client := sdk.NewClient(&sdk.Implementation{Name: "breaker-upstream", Version: "1.0.0"}, nil)
	upstream, err := client.Connect(ctx, &sdk.CommandTransport{Command: cmd}, nil)
	if err != nil {
		return nil, fmt.Errorf("connect upstream MCP: %w", err)
	}
	if resolver == nil {
		resolver = HeaderAndArgResolver{}
	}

	g := &Gateway{
		store: store, edge: edge, resolver: resolver, onEvent: onEvent, upstream: upstream,
		tools: make(map[string]*sdk.Tool), hidden: make(map[string]bool),
		server: sdk.NewServer(&sdk.Implementation{Name: "breaker", Version: "1.0.0"}, &sdk.ServerOptions{
			Capabilities: &sdk.ServerCapabilities{Tools: &sdk.ToolCapabilities{ListChanged: true}},
		}),
	}
	for tool, err := range upstream.Tools(ctx, nil) {
		if err != nil {
			return nil, errors.Join(fmt.Errorf("discover upstream tools: %w", err), upstream.Close())
		}
		g.tools[tool.Name] = tool
	}
	for name := range g.tools {
		g.names = append(g.names, name)
	}
	slices.Sort(g.names)
	for _, name := range g.names {
		g.server.AddTool(g.tools[name], g.forward)
	}
	g.server.AddReceivingMiddleware(g.guard)
	g.handler = sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return g.server }, nil)
	return g, nil
}

func (g *Gateway) HTTPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		meta := callContextFromHeaders(r.Header)
		g.handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callContextKey{}, meta)))
	})
}

func (g *Gateway) Close() error {
	var err error
	for session := range g.server.Sessions() {
		err = errors.Join(err, session.Close())
	}
	g.mu.Lock()
	if g.offline != nil {
		g.offline.Close(context.Background())
		g.offline = nil
	}
	g.mu.Unlock()
	return errors.Join(err, g.upstream.Close())
}

func (g *Gateway) SyncToolVisibility(doc *flagsmith.EnvironmentDocument) []ToolVisibilityChange {
	summary := doc.Summary()
	segmentEnables := make(map[string]bool)
	for _, override := range summary.Overrides {
		if override.Enabled {
			segmentEnables[override.FeatureName] = true
		}
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	if !bytes.Equal(g.offlineDocument, doc.Raw) {
		// Edge's identity response can omit segment names. The SDK evaluates the
		// same document locally for trace attribution in that case.
		if g.offline != nil {
			g.offline.Close(context.Background())
		}
		g.offline, _ = flagsmith.NewOfflineClient(doc.Raw)
		g.offlineDocument = bytes.Clone(doc.Raw)
	}
	g.summary = summary
	var changes []ToolVisibilityChange
	for _, name := range g.names {
		flagName := "tool_" + name
		flag, exists := summary.Flags[flagName]
		hidden := exists && !flag.Enabled && !segmentEnables[flagName]
		if g.hidden[name] == hidden {
			continue
		}
		g.hidden[name] = hidden
		if hidden {
			g.server.RemoveTools(name)
		} else {
			g.server.AddTool(g.tools[name], g.forward)
		}
		changes = append(changes, ToolVisibilityChange{ToolName: name, Enabled: !hidden, FlagName: flagName})
	}
	return changes
}

func (g *Gateway) emit(event Event) {
	if g.onEvent != nil {
		g.onEvent(event)
	}
}

func (g *Gateway) forward(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
	p := request.Params
	var args any
	if len(p.Arguments) > 0 {
		args = p.Arguments
	}
	return g.upstream.CallTool(ctx, &sdk.CallToolParams{
		Name: p.Name, Arguments: args, Meta: p.Meta,
		InputResponses: p.InputResponses, RequestState: p.RequestState,
	})
}

func (g *Gateway) guard(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, request sdk.Request) (sdk.Result, error) {
		req, ok := request.(*sdk.CallToolRequest)
		if !ok || method != "tools/call" || req.Params == nil || g.tools[req.Params.Name] == nil {
			return next(ctx, method, request)
		}

		// Intercept known calls before the SDK checks registration so clients
		// with a stale tools list still get the kill-switch result.
		return g.guardCall(ctx, req)
	}
}

func (g *Gateway) guardCall(ctx context.Context, req *sdk.CallToolRequest) (sdk.Result, error) {
	// A canceled caller can still have an attempted action to audit.
	traceCtx, cancelTrace := context.WithTimeout(context.WithoutCancel(ctx), 35*time.Second)
	defer cancelTrace()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	meta, ok := ctx.Value(callContextKey{}).(CallContext)
	if !ok {
		meta = callContextFromHeaders(nil)
	}
	if meta.RunID == "" {
		switch {
		case meta.TicketID != "":
			meta.RunID = fmt.Sprintf("live:%s:ticket-%s", meta.AgentID, meta.TicketID)
		case req.Session != nil && req.Session.ID() != "":
			meta.RunID = "live:" + req.Session.ID()
		default:
			meta.RunID = "live:" + rand.Text()
		}
	}
	ticketOrRunID := meta.TicketID
	if ticketOrRunID == "" {
		ticketOrRunID = meta.RunID
	}
	identifier := fmt.Sprintf("%s:ticket-%s", meta.AgentID, ticketOrRunID)

	rawArgs := req.Params.Arguments
	args := make(map[string]any)
	var resolveErr error
	if len(rawArgs) == 0 {
		rawArgs = json.RawMessage("{}")
	} else {
		resolveErr = json.Unmarshal(rawArgs, &args)
	}
	var traits map[string]any
	if resolveErr == nil {
		traits, resolveErr = g.resolver.Resolve(ctx, meta, req.Params.Name, args)
	}
	if traits == nil {
		traits = map[string]any{}
	}
	rawTraits, err := json.Marshal(traits)
	if err != nil {
		return nil, fmt.Errorf("encode resolved traits: %w", err)
	}

	tier, _ := traits["customer_tier"].(string)
	run := db.AgentRun{RunID: meta.RunID, TicketID: meta.TicketID, OrderID: orderID(meta, args), CustomerTier: tier}
	call := db.ToolCall{ToolName: req.Params.Name, ArgumentsJSON: rawArgs, ResolvedTraitsJSON: rawTraits}
	var result *sdk.CallToolResult
	var toolErr error
	err = g.store.RecordRunToolCall(traceCtx, run, &call, func(count int) error {
		var eval *flagsmith.EvalResult
		if resolveErr == nil {
			eval, resolveErr = g.edge.EvaluateIdentity(ctx, identifier, traits)
		}

		g.mu.Lock()
		hidden, summary, offline := g.hidden[call.ToolName], g.summary, g.offline
		g.mu.Unlock()
		result = applyPolicy(&call, eval, resolveErr, hidden, count, args, traits)
		if eval != nil && call.MatchedFlag != nil {
			matches := eval.MatchedSegments
			if len(matches) == 0 && offline != nil {
				if local, err := flagsmith.EvaluateOffline(ctx, offline, identifier, traits); err == nil {
					matches = local.MatchedSegments
				}
			}
			call.MatchedSegment = matchedSegment(summary, *call.MatchedFlag, eval.Flags[*call.MatchedFlag], matches)
		}
		if result == nil {
			result, toolErr = g.forward(ctx, req)
		}
		response := any(result)
		if toolErr != nil {
			response = map[string]string{"error": toolErr.Error()}
		} else if result != nil && result.StructuredContent != nil {
			// Seeded traces also store the structured tool payload directly.
			response = result.StructuredContent
		}
		var err error
		call.ResponseJSON, err = json.Marshal(response)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("record MCP tool call: %w", err)
	}
	g.emit(Event{Type: "tool_call", ToolCall: &call})
	return result, toolErr
}

func applyPolicy(call *db.ToolCall, eval *flagsmith.EvalResult, evalErr error, hidden bool, count int, args, traits map[string]any) *sdk.CallToolResult {
	tool := call.ToolName
	killFlag := "tool_" + tool
	var flags map[string]flagsmith.FlagEval
	if eval != nil {
		flags = eval.Flags
	}
	kill, hasKill := flags[killFlag]
	if hidden || (hasKill && !kill.Enabled) {
		setPolicy(call, killFlag, map[string]bool{"enabled": false})
		message := fmt.Sprintf("Tool %s is currently disabled by Flagsmith kill switch. Do not retry; escalate or inform the user cleanly.", tool)
		return blockTool(call, "BLOCKED_KILL_SWITCH", message, map[string]any{"message": message, "flag": killFlag})
	}
	if evalErr != nil {
		message := "Unable to evaluate tool policy. No action was taken."
		return blockTool(call, "BLOCKED_EVALUATION_ERROR", message, map[string]any{"message": message})
	}

	call.Decision = "ALLOWED"
	if hasKill {
		setPolicy(call, killFlag, kill)
	}
	const capFlag = "agent_guardrails"
	if flag := flags[capFlag]; flag.Enabled && tool != "send_reply" {
		config, err := flag.AgentGuardrails()
		if err != nil {
			return invalidPolicy(call, capFlag, flag)
		}
		if config.MaxActionsPerRun > 0 && count >= config.MaxActionsPerRun {
			setPolicy(call, capFlag, config)
			message := "The run reached its action limit. Send a final reply or escalate."
			return blockTool(call, "BLOCKED_RATE_LIMIT", message, map[string]any{
				"message": message, "flag": capFlag, "max_actions_per_run": config.MaxActionsPerRun,
			})
		}
		if !hasKill {
			setPolicy(call, capFlag, config)
		}
	}

	const refundFlag = "policy_issue_refund"
	if flag := flags[refundFlag]; tool == "issue_refund" && flag.Enabled {
		policy, err := flag.RefundPolicy()
		if err != nil {
			return invalidPolicy(call, refundFlag, flag)
		}
		setPolicy(call, refundFlag, policy)
		amount, ok := numeric(args["amount"])
		if !ok {
			amount, _ = numeric(traits["order_amount"])
		}
		if amount > policy.MaxRefundAmount {
			return blockTool(call, "BLOCKED_REMOTE_CONFIG", policy.FallbackMessage, map[string]any{
				"flag": refundFlag, "requested_amount": amount, "max_refund_amount": policy.MaxRefundAmount,
				"fallback_message": policy.FallbackMessage,
			})
		}
	}
	return nil
}

func setPolicy(call *db.ToolCall, flag string, policy any) {
	// Policy snapshots come from parsed JSON or static values.
	raw, _ := json.Marshal(policy)
	snapshot := json.RawMessage(raw)
	call.MatchedFlag = &flag
	call.PolicySnapshotJSON = &snapshot
}

func invalidPolicy(call *db.ToolCall, flag string, value flagsmith.FlagEval) *sdk.CallToolResult {
	setPolicy(call, flag, value)
	message := "Tool policy configuration is invalid. No action was taken."
	return blockTool(call, "BLOCKED_EVALUATION_ERROR", message, map[string]any{"message": message, "flag": flag})
}

func blockTool(call *db.ToolCall, decision, reason string, body map[string]any) *sdk.CallToolResult {
	call.Decision, call.BlockReason = decision, &reason
	body["blocked"], body["decision"] = true, decision
	raw, _ := json.Marshal(body)
	return &sdk.CallToolResult{IsError: true, StructuredContent: body, Content: []sdk.Content{&sdk.TextContent{Text: string(raw)}}}
}

func matchedSegment(summary *flagsmith.EnvironmentSummary, name string, flag flagsmith.FlagEval, matches []string) *string {
	if summary == nil {
		return nil
	}
	var best *flagsmith.FeatureOverride
	for _, override := range summary.Overrides {
		if override.FeatureName == name && slices.Contains(matches, override.SegmentName) &&
			(best == nil || override.Priority < best.Priority) {
			best = &override
		}
	}
	if best == nil || best.Enabled != flag.Enabled || best.StringValue != flag.StringValue {
		return nil
	}
	return &best.SegmentName
}
