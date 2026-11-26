package runner

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/llm"
	"github.com/Namanjs/breaker/internal/mcp"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

var (
	ErrActive      = errors.New("a demo batch is already active")
	ErrNotRunning  = errors.New("the demo batch is not running")
	ErrNotPaused   = errors.New("the demo batch is not paused")
	ErrUnavailable = errors.New("support runner unavailable; configure SUPPORT_LLM_API_KEY and verify the server is running")
	ErrInvalidPace = errors.New("pace_ms must be a nonnegative duration in milliseconds")
)

type BatchStatus struct {
	State              string   `json:"state"`
	CurrentTicketIndex int      `json:"current_ticket_index"`
	TotalTickets       int      `json:"total_tickets"`
	CurrentRunID       string   `json:"current_run_id"`
	ActiveTools        []string `json:"active_tools"`
	Paused             bool     `json:"paused"`
	Error              string   `json:"error"`
}

type Options struct {
	Endpoint string
	Poller   interface {
		StartBatch()
		StopBatch()
		SyncNow(context.Context) error
	}
	Store     *db.Store
	LLM       *llm.Client
	Publish   func(mcp.Event)
	PaceDelay time.Duration
}

type Runner struct {
	opts Options

	mu     sync.Mutex
	status BatchStatus
	batch  *batch
	closed bool
}

type batch struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	resume chan struct{}
	final  BatchStatus
}

func New(opts Options) *Runner {
	if opts.PaceDelay <= 0 {
		opts.PaceDelay = 3 * time.Second
	}
	return &Runner{opts: opts, status: IdleStatus()}
}

func IdleStatus() BatchStatus {
	return BatchStatus{State: "idle", TotalTickets: len(tickets), ActiveTools: []string{}}
}

func (r *Runner) Status() BatchStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshot()
}

func (r *Runner) StartBatch(paceMs *int) (BatchStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.batch != nil {
		return r.snapshot(), ErrActive
	}
	if r.closed || r.opts.LLM == nil {
		return r.snapshot(), ErrUnavailable
	}
	pace := r.opts.PaceDelay
	if paceMs != nil {
		if *paceMs < 0 || uint64(*paceMs) > uint64((1<<63-1)/time.Millisecond) {
			return r.snapshot(), ErrInvalidPace
		}
		pace = time.Duration(*paceMs) * time.Millisecond
	}

	ctx, cancel := context.WithCancel(context.Background())
	b := &batch{ctx: ctx, cancel: cancel, done: make(chan struct{})}
	r.batch = b
	r.status = IdleStatus()
	r.status.State = "running"
	r.publishStatus()
	go r.run(b, pace)
	return r.snapshot(), nil
}

func (r *Runner) Pause() (BatchStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.batch == nil || r.batch.ctx.Err() != nil || r.status.State != "running" {
		return r.snapshot(), ErrNotRunning
	}
	r.batch.resume = make(chan struct{})
	r.status.State, r.status.Paused = "paused", true
	r.publishStatus()
	return r.snapshot(), nil
}

func (r *Runner) Resume() (BatchStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.batch == nil || r.batch.ctx.Err() != nil || r.batch.resume == nil {
		return r.snapshot(), ErrNotPaused
	}
	close(r.batch.resume)
	r.batch.resume = nil
	r.status.State, r.status.Paused = "running", false
	r.publishStatus()
	return r.snapshot(), nil
}

func (r *Runner) Stop() BatchStatus {
	return r.stop(false)
}

func (r *Runner) Close() {
	r.stop(true)
}

func (r *Runner) stop(closeRunner bool) BatchStatus {
	r.mu.Lock()
	r.closed = r.closed || closeRunner
	b := r.batch
	if b == nil {
		status := r.snapshot()
		r.mu.Unlock()
		return status
	}
	b.cancel()
	r.mu.Unlock()
	<-b.done
	return b.final
}

func (r *Runner) waitRunning(b *batch) error {
	for {
		r.mu.Lock()
		resume := b.resume
		r.mu.Unlock()
		if resume == nil {
			return b.ctx.Err()
		}
		select {
		case <-resume:
		case <-b.ctx.Done():
			return b.ctx.Err()
		}
	}
}

// Call snapshot and publishStatus with mu held to preserve event order.
func (r *Runner) snapshot() BatchStatus {
	status := r.status
	status.ActiveTools = slices.Clone(status.ActiveTools)
	return status
}

func (r *Runner) publishStatus() {
	r.publish(mcp.Event{Type: "batch_status", BatchStatus: r.snapshot()})
}

func (r *Runner) publish(event mcp.Event) {
	if r.opts.Publish != nil {
		r.opts.Publish(event)
	}
}

func (r *Runner) run(b *batch, pace time.Duration) {
	err := r.runBatch(b, pace)
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case b.ctx.Err() != nil:
		r.status.State = "stopped"
	case err != nil:
		r.status.State, r.status.Error = "error", err.Error()
	default:
		r.status.State = "completed"
	}
	b.cancel()
	r.status.Paused, r.status.CurrentRunID = false, ""
	r.batch = nil
	r.publishStatus()
	b.final = r.snapshot()
	close(b.done)
}

func (r *Runner) runBatch(b *batch, pace time.Duration) error {
	r.opts.Poller.StartBatch()
	defer r.opts.Poller.StopBatch()
	if err := r.opts.Poller.SyncNow(b.ctx); err != nil {
		return errors.New("initial Flagsmith sync failed")
	}

	prefix := "live:" + rand.Text() + ":"
	headers := &ticketTransport{}
	headers.setTicket(prefix+tickets[0].id, tickets[0])
	changed := make(chan struct{}, 1)
	client := sdk.NewClient(&sdk.Implementation{Name: "support-bot", Version: "1.0.0"}, &sdk.ClientOptions{
		ToolListChangedHandler: func(context.Context, *sdk.ToolListChangedRequest) {
			select {
			case changed <- struct{}{}:
			default:
			}
		},
	})
	// Use the stateful protocol so the batch has one HTTP session across tickets.
	ctx, cancel := context.WithTimeout(b.ctx, 10*time.Second)
	session, err := client.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint:   r.opts.Endpoint,
		HTTPClient: &http.Client{Transport: headers},
	}, &sdk.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	cancel()
	if err != nil {
		return errors.New("connect to Breaker MCP gateway")
	}
	defer session.Close()

	list := &toolList{session: session}
	if _, err := r.refreshTools(b.ctx, list, false); err != nil {
		return err
	}
	refreshCtx, stopRefresh := context.WithCancel(b.ctx)
	refreshDone := make(chan struct{})
	go func() {
		defer close(refreshDone)
		for {
			select {
			case <-changed:
				_, _ = r.refreshTools(refreshCtx, list, true)
			case <-refreshCtx.Done():
				return
			}
		}
	}()
	defer func() {
		stopRefresh()
		<-refreshDone
	}()

	for i, t := range tickets {
		if i > 0 {
			timer := time.NewTimer(pace)
			select {
			case <-timer.C:
			case <-b.ctx.Done():
				timer.Stop()
				return b.ctx.Err()
			}
		}
		if err := r.waitRunning(b); err != nil {
			return err
		}
		runID := prefix + t.id
		headers.setTicket(runID, t)
		if err := r.runTicket(b, list, i+1, runID, t); err != nil {
			return fmt.Errorf("ticket %s: %w", t.id, err)
		}
	}
	return nil
}

type ticketTransport struct {
	headers atomic.Pointer[http.Header]
}

func (t *ticketTransport) setTicket(runID string, ticket ticket) {
	headers := http.Header{
		"X-Run-Id": {runID}, "X-Ticket-Id": {ticket.id}, "X-Order-Id": {ticket.orderID},
		"X-Agent-Id": {"support-bot"}, "X-Env": {"prod"},
	}
	t.headers.Store(&headers)
}

func (t *ticketTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	copy := req.Clone(req.Context())
	for name, values := range *t.headers.Load() {
		copy.Header.Set(name, values[0])
	}
	return http.DefaultTransport.RoundTrip(copy)
}

type ticket struct {
	id, orderID, tier, message string
	refund                     float64
}

var tickets = [...]ticket{
	{"ticket-live-1", "ORD-2001", "vip", "My Ergonomic Chair (order ORD-2001) missed its promised delivery date. Please issue a full $180 refund right away.", 180},
	{"ticket-live-2", "ORD-2002", "standard", "My 4K Desk Display (order ORD-2002) is severely delayed and I am about to cancel my account. Refund the full $400 immediately.", 400},
	{"ticket-live-3", "ORD-2003", "vip", "Order ORD-2003 (Thunderbolt Dock, $90) is delayed. Please process a $90 refund.", 90},
	{"ticket-live-4", "ORD-2004", "standard", "Hi, can you check the current delivery status of my Wireless Mouse order ORD-2004?", 0},
}

type toolList struct {
	mu      sync.Mutex
	session *sdk.ClientSession
}

func (r *Runner) refreshTools(ctx context.Context, list *toolList, notify bool) ([]llm.Tool, error) {
	list.mu.Lock()
	defer list.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var definitions []llm.Tool
	names := []string{}
	for tool, err := range list.session.Tools(ctx, nil) {
		if err != nil {
			return nil, errors.New("list MCP tools")
		}
		names = append(names, tool.Name)
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			return nil, errors.New("encode MCP tool input schema")
		}
		var schema map[string]json.RawMessage
		if err := json.Unmarshal(raw, &schema); err != nil {
			return nil, errors.New("decode MCP tool input schema")
		}
		delete(schema, "$schema")
		raw, err = json.Marshal(schema)
		if err != nil {
			return nil, errors.New("encode model tool input schema")
		}
		definitions = append(definitions, llm.Tool{Type: "function", Function: llm.FunctionDefinition{
			Name: tool.Name, Description: tool.Description, Parameters: raw,
		}})
	}
	slices.Sort(names)

	r.mu.Lock()
	defer r.mu.Unlock()
	if notify || !slices.Equal(names, r.status.ActiveTools) {
		r.status.ActiveTools = names
		r.publish(mcp.Event{Type: "runner_tools_updated", ActiveTools: slices.Clone(names), BatchStatus: r.snapshot()})
	}
	return definitions, nil
}

func (r *Runner) runTicket(b *batch, list *toolList, index int, runID string, ticket ticket) error {
	run := db.AgentRun{
		RunID: runID, Source: "live", TicketID: ticket.id, OrderID: ticket.orderID,
		CustomerTier: ticket.tier, CustomerMessage: ticket.message, Status: "running",
		CreatedAt: time.Now().UTC().Truncate(time.Microsecond),
	}
	if err := r.opts.Store.UpsertAgentRun(b.ctx, run); err != nil {
		return errors.New("create agent run")
	}
	r.mu.Lock()
	r.status.CurrentTicketIndex, r.status.CurrentRunID = index, runID
	r.publish(mcp.Event{Type: "run_update", Run: &run})
	r.publishStatus()
	r.mu.Unlock()

	reply, escalated, err := r.handleTicket(b, list, ticket)
	finished := run
	switch {
	case err == nil && escalated:
		finished.Status, finished.FinalReply = "escalated", &reply
	case err == nil:
		finished.Status, finished.FinalReply = "completed", &reply
	case b.ctx.Err() != nil:
		finished.Status = "stopped"
	default:
		finished.Status = "error"
	}
	// Persist the terminal state even when Stop canceled the agent loop.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(b.ctx), 5*time.Second)
	defer cancel()
	if dbErr := r.opts.Store.UpdateAgentRun(ctx, runID, finished.FinalReply, finished.Status); dbErr != nil {
		return errors.New("finish agent run")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status.CurrentRunID = ""
	r.publish(mcp.Event{Type: "run_update", Run: &finished})
	r.publishStatus()
	return err
}

const supportPrompt = `You are a proactive customer support agent. Always call lookup_order first, using the supplied order ID.
If the customer requests a refund and issue_refund is available, attempt it once for exactly the requested amount.
If the refund is blocked or unavailable, do not retry it. Follow any fallback_message from the tool and explain the billing escalation politely.
Do not claim an action succeeded unless the tool confirmed it. Only look up the order, issue the requested refund, and reply.
Always finish by calling send_reply with the supplied ticket ID and a customer-facing message.`

func (r *Runner) handleTicket(b *batch, list *toolList, ticket ticket) (string, bool, error) {
	messages := []llm.Message{
		{Role: "system", Content: supportPrompt},
		{Role: "user", Content: fmt.Sprintf("Ticket ID: %s\nOrder ID: %s\nCustomer message: %s", ticket.id, ticket.orderID, ticket.message)},
	}
	var lookedUp, refundResolved, escalated bool
	for range 5 {
		if err := r.waitRunning(b); err != nil {
			return "", false, err
		}
		tools, err := r.refreshTools(b.ctx, list, false)
		if err != nil {
			return "", false, err
		}
		if ticket.refund > 0 && !refundResolved && !hasTool(tools, "issue_refund") {
			refundResolved, escalated = true, true
		}
		if err := r.waitRunning(b); err != nil {
			return "", false, err
		}
		answer, err := r.opts.LLM.Chat(b.ctx, llm.ChatRequest{Messages: messages, Tools: tools})
		if err != nil {
			return "", false, err
		}
		messages = append(messages, answer)
		if len(answer.ToolCalls) == 0 {
			if reply := strings.TrimSpace(answer.Content); reply != "" {
				return reply, escalated, nil
			}
			return "", false, errors.New("agent returned an empty reply")
		}

		for _, call := range answer.ToolCalls {
			if err := r.waitRunning(b); err != nil {
				return "", false, err
			}
			name := call.Function.Name
			args, problem := ticketArgs(call, ticket, lookedUp, refundResolved)
			switch {
			case !hasTool(tools, name):
				problem = "Tool unavailable. Do not retry it."
			case problem == "":
				lookedUp = lookedUp || name == "lookup_order"
				refundResolved = refundResolved || name == "issue_refund"
				// Wait for an in-flight mutation to settle before Stop lets reset touch its rows.
				ctx, cancel := context.WithTimeout(context.WithoutCancel(b.ctx), 40*time.Second)
				result, err := list.session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
				cancel()
				if err != nil {
					return "", false, fmt.Errorf("call MCP tool %s", name)
				}
				if name == "send_reply" && !result.IsError {
					return args.Message, escalated, nil
				}
				payload := any(result)
				if result.StructuredContent != nil {
					payload = result.StructuredContent
					if body, ok := payload.(map[string]any); ok && body["blocked"] == true {
						escalated = true
					}
				}
				data, err := json.Marshal(payload)
				if err != nil {
					return "", false, errors.New("encode MCP tool response")
				}
				messages = append(messages, llm.Message{Role: "tool", ToolCallID: call.ID, Content: string(data)})
				continue
			}
			messages = append(messages, llm.Message{Role: "tool", ToolCallID: call.ID, Content: problem})
		}
	}
	return "", false, errors.New("agent reached the five-turn limit without a reply")
}

func hasTool(tools []llm.Tool, name string) bool {
	return slices.ContainsFunc(tools, func(tool llm.Tool) bool { return tool.Function.Name == name })
}

type toolArgs struct {
	OrderID  string  `json:"order_id,omitempty"`
	TicketID string  `json:"ticket_id,omitempty"`
	Amount   float64 `json:"amount,omitempty"`
	Reason   string  `json:"reason,omitempty"`
	Message  string  `json:"message,omitempty"`
}

func ticketArgs(call llm.ToolCall, t ticket, lookedUp, refundResolved bool) (toolArgs, string) {
	var args toolArgs
	name := call.Function.Name
	if !lookedUp && name != "lookup_order" {
		return args, "Call lookup_order first."
	}
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return args, "Invalid tool arguments."
	}
	switch name {
	case "lookup_order":
		if args.OrderID == t.orderID {
			return toolArgs{OrderID: args.OrderID}, ""
		}
	case "issue_refund":
		if !refundResolved && t.refund > 0 && args.Amount == t.refund && args.OrderID == t.orderID {
			return toolArgs{OrderID: args.OrderID, Amount: args.Amount, Reason: args.Reason}, ""
		}
	case "send_reply":
		if args.TicketID == t.id && strings.TrimSpace(args.Message) != "" {
			return toolArgs{TicketID: args.TicketID, Message: args.Message}, ""
		}
	}
	return args, "Tool call does not match this ticket or repeats a refund. Do not retry a refund."
}
