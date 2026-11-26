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
	DeploymentID      int64                  `json:"deployment_id,omitempty"`
	Type              string                 `json:"type"`
	Run               *db.AgentRun           `json:"run,omitempty"`
	ExperimentStatus  any                    `json:"experiment_status,omitempty"`
	BatchStatus       any                    `json:"batch_status,omitempty"`
	ActiveTools       []string               `json:"active_tools,omitempty"`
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
	return g.handler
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
		hidden := summary.ToolHidden(name)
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
	// The session context can retain init-time values. Extra carries this call's headers.
	var headers http.Header
	if req.Extra != nil {
		headers = req.Extra.Header
	}
	meta := callContextFromHeaders(headers)
	if meta.RunID == "" {
		switch {
		case meta.TaskID != "":
			meta.RunID = fmt.Sprintf("live:%s:task-%s", meta.AgentID, meta.TaskID)
		case req.Session != nil && req.Session.ID() != "":
			meta.RunID = "live:" + req.Session.ID()
		default:
			meta.RunID = "live:" + rand.Text()
		}
	}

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

	tier, _ := traits["account_tier"].(string)
	env, _ := traits["env"].(string)
	if env == "" {
		env = meta.Env
	}
	id := recordID(meta, args)
	cohort := traits[flagsmith.ExperimentCohortTrait] == flagsmith.ExperimentTransferCohort || meta.inTransferExperiment()
	experimentRecord := strings.HasPrefix(id, "EXP-")
	experiment := cohort || experimentRecord
	source := "live"
	if experiment {
		source = "experiment"
	}
	identifier := flagsmith.ScopedIdentity(meta.AgentID, meta.TaskID, meta.RunID)
	if cohort && experimentRecord {
		identifier = flagsmith.ExperimentIdentity(id)
	}
	if id != "" && cohort != experimentRecord {
		resolveErr = errors.New("the record is outside this run's traffic source")
	}

	run := db.AgentRun{Source: source, RunID: meta.RunID, AgentID: meta.AgentID, Env: env, TaskID: meta.TaskID, RecordID: id, Tier: tier}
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
		if eval != nil && len(eval.MatchedSegments) == 0 {
			requiresVIPCheck := experiment && call.ToolName == "transfer_funds" && eval.Flags[flagsmith.ExperimentTransferFlag].Enabled
			if offline != nil {
				if local, err := flagsmith.EvaluateOffline(ctx, offline, identifier, traits); err == nil {
					eval.MatchedSegments = local.MatchedSegments
				} else if requiresVIPCheck {
					resolveErr = err
				}
			} else if requiresVIPCheck {
				resolveErr = errors.New("unable to resolve protected experiment segments")
			}
		}
		result = applyPolicy(&call, eval, resolveErr, hidden, count, args, traits, summary)
		if eval != nil && call.MatchedFlag != nil {
			call.MatchedSegment = flagsmith.MatchedSegment(summary, *call.MatchedFlag, eval.Flags[*call.MatchedFlag], eval.MatchedSegments)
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
	if !experiment {
		g.emit(Event{Type: "tool_call", ToolCall: &call})
	}
	return result, toolErr
}

func applyPolicy(call *db.ToolCall, eval *flagsmith.EvalResult, evalErr error, hidden bool, count int, args, traits map[string]any, summary *flagsmith.EnvironmentSummary) *sdk.CallToolResult {
	policy := flagsmith.EvaluateToolPolicy(call.ToolName, eval, evalErr, hidden, count, args, traits, summary)
	call.Decision = policy.Decision
	if policy.ExperimentVariant != "" {
		call.ExperimentVariant = &policy.ExperimentVariant
	}
	if policy.Flag != "" {
		// Policy snapshots come from parsed JSON or static values.
		raw, _ := json.Marshal(policy.Snapshot)
		snapshot := json.RawMessage(raw)
		call.MatchedFlag = &policy.Flag
		call.PolicySnapshotJSON = &snapshot
	}
	if policy.BlockResponse == nil {
		return nil
	}
	call.BlockReason = &policy.Reason
	raw, _ := json.Marshal(policy.BlockResponse)
	return &sdk.CallToolResult{IsError: true, StructuredContent: policy.BlockResponse, Content: []sdk.Content{&sdk.TextContent{Text: string(raw)}}}
}
