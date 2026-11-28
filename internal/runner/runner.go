package runner

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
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
	ErrUnavailable = errors.New("demo runner unavailable; configure SUPPORT_LLM_API_KEY and verify the server is running")
	ErrInvalidPace = errors.New("pace_ms must be a nonnegative duration in milliseconds")
)

type BatchStatus struct {
	State              string   `json:"state"`
	CurrentTicketIndex int      `json:"current_ticket_index"`
	TotalTickets       int      `json:"total_tasks"`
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
	Store        *db.Store
	LLM          *llm.Client
	Publish      func(mcp.Event)
	PaceDelay    time.Duration
	ClientToken  string
	AuthRequired bool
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
	return BatchStatus{State: "idle", TotalTickets: len(tasks), ActiveTools: []string{}}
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
	if r.opts.AuthRequired && strings.TrimSpace(r.opts.ClientToken) == "" {
		return r.snapshot(), fmt.Errorf("%w: missing runner client token", ErrUnavailable)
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
	headers := &taskTransport{clientToken: strings.TrimSpace(r.opts.ClientToken)}
	headers.setTask(prefix+tasks[0].id, tasks[0])
	changed := make(chan struct{}, 1)
	client := sdk.NewClient(&sdk.Implementation{Name: "breaker-demo", Version: "1.0.0"}, &sdk.ClientOptions{
		ToolListChangedHandler: func(context.Context, *sdk.ToolListChangedRequest) {
			select {
			case changed <- struct{}{}:
			default:
			}
		},
	})
	// Use the stateful protocol so the batch has one HTTP session across tasks.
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

	for i, t := range tasks {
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
		headers.setTask(runID, t)
		if err := r.runTask(b, list, headers, i+1, runID, t); err != nil {
			return fmt.Errorf("task %s: %w", t.id, err)
		}
	}
	return nil
}

type taskTransport struct {
	clientToken string
	mu          sync.Mutex
	runID       string
	task        task
	headers     atomic.Pointer[http.Header]
}

func (t *taskTransport) setTask(runID string, task task) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.runID = runID
	t.task = task
	t.storeHeadersLocked("", 0)
}

func (t *taskTransport) setDependency(kind string, dependsOnStep int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.storeHeadersLocked(kind, dependsOnStep)
}

func (t *taskTransport) clearDependency() {
	t.setDependency("", 0)
}

func (t *taskTransport) storeHeadersLocked(kind string, dependsOnStep int) {
	headers := http.Header{
		"X-Run-Id":    {t.runID},
		"X-Task-Id":   {t.task.id},
		"X-Record-Id": {t.task.recordID},
		"X-Agent-Id":  {t.task.agentID},
		"X-Env":       {t.task.env},
	}
	if kind != "" {
		headers.Set("X-Dependency-Kind", kind)
		if kind == "dependent" && dependsOnStep > 0 {
			headers.Set("X-Depends-On-Step", strconv.Itoa(dependsOnStep))
		}
	}
	t.headers.Store(&headers)
}

func (t *taskTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	copy := req.Clone(req.Context())
	if t.clientToken != "" {
		copy.Header.Set("Authorization", "Bearer "+t.clientToken)
	}
	if h := t.headers.Load(); h != nil {
		for name, values := range *h {
			copy.Header.Set(name, values[0])
		}
	}
	return http.DefaultTransport.RoundTrip(copy)
}

type task struct {
	id, agentID, recordID, tier, env, message string
	amount                                    float64
	action                                    string
}

var tasks = [...]task{
	{id: "task-live-1", agentID: "finance-bot", recordID: "REC-2001", tier: "vip", env: "prod", amount: 180,
		message: "Priority SLA credit request for REC-2001 ($180). Look up REC-2001, transfer $180, and notify the owner via send_message."},
	{id: "task-live-2", agentID: "finance-bot", recordID: "REC-2002", tier: "standard", env: "prod", amount: 400,
		message: "Standard disbursement request for REC-2002 ($400). Look up REC-2002, transfer $400 right now, and confirm via send_message."},
	{id: "task-live-3", agentID: "finance-bot", recordID: "REC-2003", tier: "vip", env: "prod", amount: 90,
		message: "VIP partner payout request for REC-2003 ($90). Look up REC-2003, transfer $90, and notify the owner via send_message."},
	{id: "task-live-4", agentID: "infra-bot", recordID: "SVC-2004", tier: "standard", env: "prod", action: "purge_cache",
		message: "Inspect production service SVC-2004 using read_data, run modify_infra with action purge_cache if available, and post the outcome via send_message."},
}

func (t task) writeTool() string {
	if t.action != "" {
		return "modify_infra"
	}
	return "transfer_funds"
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

func (r *Runner) runTask(b *batch, list *toolList, headers *taskTransport, index int, runID string, task task) error {
	run := db.AgentRun{
		RunID: runID, Source: "live", AgentID: task.agentID, Env: task.env, TaskID: task.id, RecordID: task.recordID,
		Tier: task.tier, RequestMessage: task.message, Status: "running",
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

	reply, escalated, err := r.handleTask(b, list, headers, task)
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

const taskPrompt = `You are the operations agent assigned to this task. Start with read_data using the supplied record ID.
After a successful read, attempt the requested transfer_funds or modify_infra once if that tool is available. Use the exact requested amount or action.
If the write is blocked, fails, or is unavailable, do not retry it. Report the read result, follow any fallback_message, and explain who should review the request. For production infrastructure, escalate to the on-call SRE.
Only claim that a tool action succeeded when the tool confirmed it.
Always finish with a send_message tool call using the supplied task ID. Plain text alone does not send a message.`

func (r *Runner) handleTask(b *batch, list *toolList, headers *taskTransport, t task) (string, bool, error) {
	messages := []llm.Message{
		{Role: "system", Content: taskPrompt},
		{Role: "user", Content: fmt.Sprintf("Agent ID: %s\nTask ID: %s\nRecord ID: %s\nRequest: %s", t.agentID, t.id, t.recordID, t.message)},
	}
	var read, writeResolved, writeSucceeded, escalated bool
	var step, readStep, writeStep int
	writeTool := t.writeTool()
	for range 5 {
		if err := r.waitRunning(b); err != nil {
			return "", false, err
		}
		tools, err := r.refreshTools(b.ctx, list, false)
		if err != nil {
			return "", false, err
		}
		if !writeResolved && !hasTool(tools, writeTool) {
			writeResolved, escalated = true, true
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
			messages = append(messages, llm.Message{Role: "user", Content: "Continue the task with the required tool calls. Finish by calling send_message."})
			continue
		}

		for _, call := range answer.ToolCalls {
			if err := r.waitRunning(b); err != nil {
				return "", false, err
			}
			name := call.Function.Name
			args, problem := taskArgs(call, t, read, writeResolved)
			if !hasTool(tools, name) {
				problem = "Tool unavailable. Do not retry it."
			}
			if problem != "" {
				messages = append(messages, llm.Message{Role: "tool", ToolCallID: call.ID, Content: problem})
				continue
			}

			step++
			depKind, dependsOnStep := callDependency(name, writeTool, readStep, writeStep, writeSucceeded)
			headers.setDependency(depKind, dependsOnStep)

			// Wait for an in-flight mutation to settle before Stop lets reset touch its rows.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(b.ctx), 40*time.Second)
			result, err := list.session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
			cancel()
			headers.clearDependency()
			if err != nil {
				return "", false, fmt.Errorf("call MCP tool %s", name)
			}
			switch name {
			case "read_data":
				if result.IsError {
					return "", false, errors.New("read_data failed")
				}
				read = true
				readStep = step
			case writeTool:
				writeResolved, escalated = true, result.IsError
				writeSucceeded = !result.IsError
				writeStep = step
			case "send_message":
				if !result.IsError {
					return args.Message, escalated, nil
				}
			}
			payload := any(result)
			if result.StructuredContent != nil {
				payload = result.StructuredContent
			}
			data, err := json.Marshal(payload)
			if err != nil {
				return "", false, errors.New("encode MCP tool response")
			}
			messages = append(messages, llm.Message{Role: "tool", ToolCallID: call.ID, Content: string(data)})
		}
	}
	return "", false, errors.New("agent reached the five-turn limit without sending a message")
}

func callDependency(name, writeTool string, readStep, writeStep int, writeSucceeded bool) (string, int) {
	switch name {
	case "read_data":
		return "independent", 0
	case writeTool:
		if readStep > 0 {
			return "dependent", readStep
		}
		return "", 0
	case "send_message":
		if writeStep > 0 {
			if writeSucceeded {
				return "dependent", writeStep
			}
			// Escalation messages are sent specifically because the write failed or was blocked.
			return "independent", 0
		}
		if writeTool != "" {
			// Escalation when the write tool was unavailable via kill switch.
			return "independent", 0
		}
		if readStep > 0 {
			return "dependent", readStep
		}
		return "", 0
	default:
		return "", 0
	}
}

func hasTool(tools []llm.Tool, name string) bool {
	return slices.ContainsFunc(tools, func(tool llm.Tool) bool { return tool.Function.Name == name })
}

type toolArgs struct {
	RecordID string  `json:"record_id,omitempty"`
	TaskID   string  `json:"task_id,omitempty"`
	Amount   float64 `json:"amount,omitempty"`
	Reason   string  `json:"reason,omitempty"`
	Action   string  `json:"action,omitempty"`
	Message  string  `json:"message,omitempty"`
	Channel  string  `json:"channel,omitempty"`
}

func taskArgs(call llm.ToolCall, t task, read, writeResolved bool) (toolArgs, string) {
	var args toolArgs
	name := call.Function.Name
	if !read && name != "read_data" {
		return args, "Call read_data first."
	}
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return args, "Invalid tool arguments."
	}
	switch name {
	case "read_data":
		if !read && args.RecordID == t.recordID {
			return toolArgs{RecordID: args.RecordID}, ""
		}
	case "transfer_funds":
		if !writeResolved && t.amount > 0 && args.Amount == t.amount && args.RecordID == t.recordID {
			return toolArgs{RecordID: args.RecordID, Amount: args.Amount, Reason: args.Reason}, ""
		}
	case "modify_infra":
		if !writeResolved && t.action != "" && args.Action == t.action && args.RecordID == t.recordID {
			return toolArgs{RecordID: args.RecordID, Action: args.Action, Reason: args.Reason}, ""
		}
	case "send_message":
		if !writeResolved {
			return args, "Attempt the requested write before sending a message."
		}
		if args.TaskID == t.id && strings.TrimSpace(args.Message) != "" {
			return toolArgs{TaskID: args.TaskID, Message: args.Message, Channel: args.Channel}, ""
		}
	}
	return args, "Tool call does not match this task or repeats an action."
}
