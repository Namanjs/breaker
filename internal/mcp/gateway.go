package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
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
	BatchStatus       any                    `json:"batch_status,omitempty"`
	ActiveTools       []string               `json:"active_tools,omitempty"`
	ToolCall          *db.ToolCall           `json:"tool_call,omitempty"`
	UpdatedAt         string                 `json:"updated_at,omitempty"`
	VisibilityChanges []ToolVisibilityChange `json:"visibility_changes,omitempty"`
}

type upstreamSession struct {
	name    string
	session *sdk.ClientSession
}

type resolvedUpstream struct {
	name       string
	command    []string
	env        map[string]string
	isStoreMCP bool
}

type Gateway struct {
	store        *db.Store
	edge         *flagsmith.EdgeClient
	resolver     TraitResolver
	onEvent      func(Event)
	upstreams    []upstreamSession
	toolUpstream map[string]*sdk.ClientSession
	clientTokens []config.ClientCredential
	server       *sdk.Server
	handler      http.Handler
	tools        map[string]*sdk.Tool
	names        []string

	sessionMu       sync.Mutex
	onConnect       func()
	onDisconnect    func()
	trackedSessions map[*sdk.ServerSession]bool
	sessionWG       sync.WaitGroup
	closed          bool

	mu              sync.Mutex
	hidden          map[string]bool
	summary         *flagsmith.EnvironmentSummary
	offline         *flagsmithSDK.Client
	offlineDocument []byte
	policyRevision  string
}

func NewGateway(ctx context.Context, cfg config.Config, store *db.Store, edge *flagsmith.EdgeClient, resolver TraitResolver, onEvent func(Event)) (*Gateway, error) {
	specs, err := resolveUpstreamSpecs(cfg)
	if err != nil {
		return nil, err
	}
	clientTokens, err := validateClientTokens(cfg.ClientTokens)
	if err != nil {
		return nil, err
	}

	if resolver == nil {
		resolver = HeaderAndArgResolver{}
	}

	g := &Gateway{
		store: store, edge: edge, resolver: resolver, onEvent: onEvent,
		toolUpstream:    make(map[string]*sdk.ClientSession),
		clientTokens:    clientTokens,
		tools:           make(map[string]*sdk.Tool),
		hidden:          make(map[string]bool),
		trackedSessions: make(map[*sdk.ServerSession]bool),
		server: sdk.NewServer(&sdk.Implementation{Name: "breaker", Version: "1.0.0"}, &sdk.ServerOptions{
			Capabilities: &sdk.ServerCapabilities{Tools: &sdk.ToolCapabilities{ListChanged: true}},
		}),
	}

	closeConnected := func() error {
		var closeErr error
		for _, u := range g.upstreams {
			closeErr = errors.Join(closeErr, u.session.Close())
		}
		return closeErr
	}

	toolOwner := make(map[string]string)
	for _, spec := range specs {
		cmd := exec.Command(spec.command[0], spec.command[1:]...)
		cmd.Env = buildUpstreamEnv(spec, cfg.DatabaseURL)
		cmd.Stderr = os.Stderr
		client := sdk.NewClient(&sdk.Implementation{Name: "breaker-upstream", Version: "1.0.0"}, nil)
		session, err := client.Connect(ctx, &sdk.CommandTransport{Command: cmd}, nil)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("connect upstream MCP %q: %w", spec.name, err), closeConnected())
		}
		g.upstreams = append(g.upstreams, upstreamSession{name: spec.name, session: session})

		for tool, err := range session.Tools(ctx, nil) {
			if err != nil {
				return nil, errors.Join(fmt.Errorf("discover upstream tools from %q: %w", spec.name, err), closeConnected())
			}
			if prev, dup := toolOwner[tool.Name]; dup {
				return nil, errors.Join(fmt.Errorf("duplicate tool name %q exposed by upstreams %q and %q", tool.Name, prev, spec.name), closeConnected())
			}
			toolOwner[tool.Name] = spec.name
			g.tools[tool.Name] = tool
			g.toolUpstream[tool.Name] = session
		}
	}

	for name := range g.tools {
		g.names = append(g.names, name)
	}
	slices.Sort(g.names)
	for _, name := range g.names {
		g.server.AddTool(g.tools[name], g.forward)
	}
	g.server.AddReceivingMiddleware(g.guard)
	mcpHandler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return g.server }, &sdk.StreamableHTTPOptions{
		DisableLocalhostProtection: isPublicBindHost(cfg.Host),
	})
	if len(g.clientTokens) > 0 {
		g.handler = g.requireBearerAuth(mcpHandler)
	} else {
		g.handler = mcpHandler
	}
	return g, nil
}

func isPublicBindHost(host string) bool {
	trimmed := strings.TrimSpace(host)
	return trimmed != "" && trimmed != "127.0.0.1" && trimmed != "localhost" && trimmed != "::1"
}

func resolveUpstreamSpecs(cfg config.Config) ([]resolvedUpstream, error) {
	if len(cfg.Upstreams) > 0 {
		seen := make(map[string]struct{}, len(cfg.Upstreams))
		resolved := make([]resolvedUpstream, 0, len(cfg.Upstreams))
		for i, spec := range cfg.Upstreams {
			name := strings.TrimSpace(spec.Name)
			if name == "" {
				return nil, fmt.Errorf("UPSTREAMS[%d]: name is required", i)
			}
			if _, exists := seen[name]; exists {
				return nil, fmt.Errorf("UPSTREAMS[%d]: duplicate upstream name %q", i, name)
			}
			seen[name] = struct{}{}
			parts, err := shellquote.Split(strings.TrimSpace(spec.Command))
			if err != nil || len(parts) == 0 || parts[0] == "" {
				return nil, fmt.Errorf("UPSTREAMS[%d] (%s): command must be an executable followed by optional quoted arguments", i, name)
			}
			resolved = append(resolved, resolvedUpstream{name: name, command: parts, env: spec.Env})
		}
		return resolved, nil
	}
	if strings.TrimSpace(cfg.UpstreamCmd) != "" {
		parts, err := shellquote.Split(cfg.UpstreamCmd)
		if err != nil || len(parts) == 0 || parts[0] == "" {
			return nil, errors.New("UPSTREAM_CMD must be an executable followed by optional quoted arguments")
		}
		return []resolvedUpstream{{name: "upstream", command: parts}}, nil
	}
	return []resolvedUpstream{{name: "store-mcp", command: []string{os.Args[0], "store-mcp"}, isStoreMCP: true}}, nil
}

// buildUpstreamEnv enforces credential inheritance isolation by giving child MCP
// subprocesses only an allowlisted non-secret runtime environment plus explicit
// per-upstream overrides (or DATABASE_URL for the built-in store-mcp).
func buildUpstreamEnv(spec resolvedUpstream, databaseURL string) []string {
	allowlist := []string{
		"PATH", "HOME", "TMPDIR", "USER", "LANG", "LC_ALL", "TZ",
		"GOCACHE", "GOPATH", "GOMODCACHE", "SYSTEMROOT",
	}
	values := make(map[string]string, len(allowlist)+len(spec.env)+1)
	for _, key := range allowlist {
		if val, ok := os.LookupEnv(key); ok {
			values[key] = val
		}
	}
	if spec.isStoreMCP {
		dbURL := strings.TrimSpace(databaseURL)
		if dbURL == "" {
			dbURL = config.DatabaseURLFromEnv()
		}
		values["DATABASE_URL"] = dbURL
	} else {
		for k, v := range spec.env {
			key := strings.TrimSpace(k)
			if key != "" && !strings.Contains(key, "=") {
				values[key] = v
			}
		}
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+values[k])
	}
	return out
}

func validateClientTokens(creds []config.ClientCredential) ([]config.ClientCredential, error) {
	if len(creds) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(creds))
	validated := make([]config.ClientCredential, 0, len(creds))
	for i, cred := range creds {
		cred.Token = strings.TrimSpace(cred.Token)
		if cred.Token == "" {
			return nil, fmt.Errorf("BREAKER_CLIENT_TOKENS[%d]: token is required", i)
		}
		if _, exists := seen[cred.Token]; exists {
			return nil, fmt.Errorf("BREAKER_CLIENT_TOKENS[%d]: duplicate token", i)
		}
		seen[cred.Token] = struct{}{}
		cred.AgentID = strings.TrimSpace(cred.AgentID)
		if cred.AgentID == "" {
			return nil, fmt.Errorf("BREAKER_CLIENT_TOKENS[%d]: agent_id is required", i)
		}
		cred.AccountTier = strings.TrimSpace(cred.AccountTier)
		cred.AllowedEnvs = slices.Clone(cred.AllowedEnvs)
		validated = append(validated, cred)
	}
	return validated, nil
}

// SetSessionLifecycle registers callbacks invoked once per connected MCP client session
// and once when that session closes or Gateway.Close tears down active sessions.
func (g *Gateway) SetSessionLifecycle(onConnect, onDisconnect func()) {
	g.sessionMu.Lock()
	if g.closed {
		g.sessionMu.Unlock()
		return
	}
	g.onConnect = onConnect
	g.onDisconnect = onDisconnect
	var toNotify int
	if onConnect != nil {
		for ss, notified := range g.trackedSessions {
			if !notified {
				g.trackedSessions[ss] = true
				toNotify++
			}
		}
	}
	g.sessionMu.Unlock()
	for range toNotify {
		onConnect()
	}
}

// AttachPoller wires MCP client session connect/disconnect events to the Poller's refcount.
func (g *Gateway) AttachPoller(p *Poller) {
	if p == nil {
		g.SetSessionLifecycle(nil, nil)
		return
	}
	g.SetSessionLifecycle(p.Acquire, p.Release)
}

func (g *Gateway) HTTPHandler() http.Handler {
	return g.handler
}

type ToolInfo struct {
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	ReadOnlyHint bool   `json:"read_only_hint"`
	InputSchema  any    `json:"input_schema,omitempty"`
}

// ToolCatalog returns a sorted snapshot of discovered upstream MCP tools.
func (g *Gateway) ToolCatalog() []ToolInfo {
	if g == nil {
		return nil
	}
	catalog := make([]ToolInfo, 0, len(g.tools))
	for _, tool := range g.tools {
		if tool == nil {
			continue
		}
		catalog = append(catalog, ToolInfo{
			Name:         tool.Name,
			Description:  tool.Description,
			ReadOnlyHint: tool.Annotations != nil && tool.Annotations.ReadOnlyHint,
			InputSchema:  tool.InputSchema,
		})
	}
	slices.SortFunc(catalog, func(a, b ToolInfo) int {
		return strings.Compare(a.Name, b.Name)
	})
	return catalog
}

func (g *Gateway) Close() error {
	g.sessionMu.Lock()
	g.closed = true
	g.sessionMu.Unlock()

	var err error
	for session := range g.server.Sessions() {
		err = errors.Join(err, session.Close())
	}
	g.sessionWG.Wait()

	g.mu.Lock()
	if g.offline != nil {
		g.offline.Close(context.Background())
		g.offline = nil
	}
	g.mu.Unlock()
	for _, u := range g.upstreams {
		err = errors.Join(err, u.session.Close())
	}
	return err
}

func (g *Gateway) maybeTrackSession(s sdk.Session) {
	ss, ok := s.(*sdk.ServerSession)
	if !ok || ss == nil || ss.InitializeParams() == nil {
		return
	}
	g.sessionMu.Lock()
	if g.closed {
		g.sessionMu.Unlock()
		return
	}
	if _, exists := g.trackedSessions[ss]; exists {
		g.sessionMu.Unlock()
		return
	}
	onConnect := g.onConnect
	g.trackedSessions[ss] = onConnect != nil
	g.sessionWG.Add(1)
	g.sessionMu.Unlock()

	if onConnect != nil {
		onConnect()
	}
	go func() {
		defer g.sessionWG.Done()
		_ = ss.Wait()
		g.untrackSession(ss)
	}()
}

func (g *Gateway) untrackSession(ss *sdk.ServerSession) {
	g.sessionMu.Lock()
	notified, exists := g.trackedSessions[ss]
	if !exists {
		g.sessionMu.Unlock()
		return
	}
	delete(g.trackedSessions, ss)
	onDisconnect := g.onDisconnect
	g.sessionMu.Unlock()

	if notified && onDisconnect != nil {
		onDisconnect()
	}
}

func (g *Gateway) authenticateHeader(authHeader string) (config.ClientCredential, bool) {
	scheme, rawToken, ok := strings.Cut(strings.TrimSpace(authHeader), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return config.ClientCredential{}, false
	}
	token := strings.TrimSpace(rawToken)
	if token == "" {
		return config.ClientCredential{}, false
	}
	tokenBytes := []byte(token)
	var matched config.ClientCredential
	found := false
	for _, cred := range g.clientTokens {
		if subtle.ConstantTimeCompare(tokenBytes, []byte(cred.Token)) == 1 {
			matched = cred
			found = true
		}
	}
	return matched, found
}

func (g *Gateway) requireBearerAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := g.authenticateHeader(r.Header.Get("Authorization")); !ok {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (g *Gateway) SyncToolVisibility(doc *flagsmith.EnvironmentDocument) []ToolVisibilityChange {
	summary := doc.Summary()
	policyRevision := flagsmith.BaselineRevisionHash(doc)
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
	g.policyRevision = policyRevision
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
	upstream := g.toolUpstream[p.Name]
	if upstream == nil {
		return nil, fmt.Errorf("unknown upstream for tool %q", p.Name)
	}
	var args any
	if len(p.Arguments) > 0 {
		args = p.Arguments
	}
	return upstream.CallTool(ctx, &sdk.CallToolParams{
		Name: p.Name, Arguments: args, Meta: p.Meta,
		InputResponses: p.InputResponses, RequestState: p.RequestState,
	})
}

func (g *Gateway) guard(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, request sdk.Request) (sdk.Result, error) {
		req, ok := request.(*sdk.CallToolRequest)
		if !ok || method != "tools/call" || req.Params == nil || g.tools[req.Params.Name] == nil {
			res, err := next(ctx, method, request)
			if err == nil {
				g.maybeTrackSession(request.GetSession())
			}
			return res, err
		}

		g.maybeTrackSession(req.Session)
		// Intercept known calls before the SDK checks registration so clients
		// with a stale tools list still get the kill-switch result.
		return g.guardCall(ctx, req)
	}
}

// guardCall enforces policy and kill-switch decisions strictly at call admission.
// Once a call passes applyPolicy and is forwarded to its owning upstream MCP server,
// it runs to completion without mid-flight cancellation (never half-aborted mid-side-effect).
// Any new call arriving after a kill-switch flip is immediately denied with
// BLOCKED_KILL_SWITCH, even from a stale client that ignored tools/list_changed.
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
	var verifiedCred *config.ClientCredential
	var resolveErr error
	if len(g.clientTokens) > 0 {
		cred, ok := g.authenticateHeader(headers.Get("Authorization"))
		if !ok {
			meta.AgentID = ""
			resolveErr = errors.New("missing or invalid client bearer token")
		} else {
			verifiedCred = &cred
			meta.applyCredential(cred)
		}
	}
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
	if len(rawArgs) == 0 {
		rawArgs = json.RawMessage("{}")
	} else if resolveErr == nil {
		decoder := json.NewDecoder(bytes.NewReader(rawArgs))
		decoder.UseNumber()
		resolveErr = decoder.Decode(&args)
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
	if verifiedCred != nil && resolveErr == nil {
		if explicitEnv := strings.TrimSpace(headers.Get("X-Env")); explicitEnv != "" && !envAllowed(explicitEnv, verifiedCred.AllowedEnvs) {
			resolveErr = fmt.Errorf("environment %q is not allowed for agent %q", explicitEnv, meta.AgentID)
		} else if !envAllowed(env, verifiedCred.AllowedEnvs) {
			resolveErr = fmt.Errorf("environment %q is not allowed for agent %q", env, meta.AgentID)
		}
	}
	id := recordID(meta, args)
	identifier := flagsmith.ScopedIdentity(meta.AgentID, meta.TaskID, meta.RunID)

	run := db.AgentRun{Source: "live", RunID: meta.RunID, AgentID: meta.AgentID, Env: env, TaskID: meta.TaskID, RecordID: id, Tier: tier}
	call := db.ToolCall{
		ToolName: req.Params.Name, ArgumentsJSON: rawArgs, ResolvedTraitsJSON: rawTraits,
		DependencyKind: meta.DependencyKind, DependsOnStep: meta.DependsOnStep,
	}
	var result *sdk.CallToolResult
	var toolErr error
	err = g.store.RecordRunToolCall(traceCtx, run, &call, func(count int) error {
		var eval *flagsmith.EvalResult
		if resolveErr == nil {
			eval, resolveErr = g.edge.EvaluateIdentity(ctx, identifier, traits)
		}

		g.mu.Lock()
		hidden, summary, offline, policyRevision := g.hidden[call.ToolName], g.summary, g.offline, g.policyRevision
		g.mu.Unlock()
		if eval != nil && offline != nil {
			if local, err := flagsmith.EvaluateOffline(ctx, offline, identifier, traits); err == nil {
				if len(eval.MatchedSegments) == 0 {
					eval.MatchedSegments = local.MatchedSegments
				}
				if policyRevision != "" && evalMatchesRevision(call.ToolName, eval, local) {
					call.PolicyRevision = policyRevision
				}
			}
		} else if resolveErr != nil && policyRevision != "" {
			// Attribute evaluation errors to the synced gateway revision so
			// post-deploy verification flags them as regressions rather than
			// silently dropping them as unattributed.
			call.PolicyRevision = policyRevision
		}
		// Admission decision happens here; once result == nil, forward executes to completion.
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
	g.emit(Event{Type: "tool_call", ToolCall: &call})
	return result, toolErr
}

func evalMatchesRevision(toolName string, edgeEval, localEval *flagsmith.EvalResult) bool {
	if edgeEval == nil || localEval == nil {
		return false
	}
	for _, flagName := range []string{"tool_" + toolName, "policy_" + toolName, "agent_guardrails"} {
		edgeFlag, edgeOK := edgeEval.Flags[flagName]
		localFlag, localOK := localEval.Flags[flagName]
		if edgeOK != localOK {
			return false
		}
		if edgeOK && (edgeFlag.Enabled != localFlag.Enabled || edgeFlag.StringValue != localFlag.StringValue) {
			return false
		}
	}
	return true
}

func applyPolicy(call *db.ToolCall, eval *flagsmith.EvalResult, evalErr error, hidden bool, count int, args, traits map[string]any, summary *flagsmith.EnvironmentSummary) *sdk.CallToolResult {
	policy := flagsmith.EvaluateToolPolicy(call.ToolName, eval, evalErr, hidden, count, args, traits, summary)
	call.Decision = policy.Decision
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
