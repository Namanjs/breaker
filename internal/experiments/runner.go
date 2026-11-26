package experiments

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
	"github.com/Namanjs/breaker/internal/mcp"
	"github.com/Namanjs/breaker/internal/seed"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

var (
	ErrActive      = errors.New("experiment traffic is already running")
	ErrUnavailable = errors.New("experiment runner unavailable")
)

type RunStatus struct {
	State     string `json:"state"`
	Completed int    `json:"completed"`
	Total     int    `json:"total"`
	Error     string `json:"error,omitempty"`
}

func IdleStatus() RunStatus {
	return RunStatus{State: "idle", Total: seed.ExperimentRecordCount}
}

type Runner struct {
	endpoint string
	store    *db.Store
	publish  func(mcp.Event)

	mu     sync.Mutex
	status RunStatus
	batch  *batch
	closed bool
}

type batch struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func New(endpoint string, store *db.Store, publish func(mcp.Event)) *Runner {
	return &Runner{endpoint: endpoint, store: store, publish: publish, status: IdleStatus()}
}

func (r *Runner) Status() RunStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

func (r *Runner) Start() (RunStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.closed || r.endpoint == "" || r.store == nil:
		return r.status, ErrUnavailable
	case r.batch != nil:
		return r.status, ErrActive
	}
	ctx, cancel := context.WithCancel(context.Background())
	b := &batch{cancel: cancel, done: make(chan struct{})}
	r.batch = b
	r.status = RunStatus{State: "running", Total: seed.ExperimentRecordCount}
	r.emit("experiment_progress")
	go r.run(ctx, b)
	return r.status, nil
}

func (r *Runner) Stop() { r.stop(false) }

func (r *Runner) Close() { r.stop(true) }

func (r *Runner) stop(closeRunner bool) {
	r.mu.Lock()
	r.closed = r.closed || closeRunner
	b := r.batch
	if b != nil {
		b.cancel()
	}
	r.mu.Unlock()
	if b != nil {
		<-b.done
	}
}

// ResetStatus clears status after the caller has stopped the batch and reset the database.
func (r *Runner) ResetStatus() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.batch == nil {
		r.status = IdleStatus()
		r.emit("experiment_updated")
	}
}

// The caller holds mu so progress and terminal events are delivered in order.
func (r *Runner) emit(event string) {
	if r.publish != nil {
		r.publish(mcp.Event{Type: event, ExperimentStatus: r.status})
	}
}

func (r *Runner) run(ctx context.Context, b *batch) {
	defer b.cancel()
	err := r.runBatch(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case ctx.Err() != nil:
		r.status.State = "stopped"
	case err != nil:
		r.status.State, r.status.Error = "error", err.Error()
	default:
		r.status.State = "completed"
	}
	r.batch = nil
	r.emit("experiment_updated")
	close(b.done)
}

func (r *Runner) runBatch(ctx context.Context) error {
	resetCtx, cancelReset := context.WithTimeout(ctx, 10*time.Second)
	err := seed.ResetExperimentRecords(resetCtx, r.store)
	cancelReset()
	if err != nil {
		return errors.New("reset experiment accounts and traces failed")
	}

	prefix := "experiment:" + rand.Text() + ":"
	var workers sync.WaitGroup
	var errOnce sync.Once
	var firstErr error
	work, cancelWork := context.WithCancel(ctx)
	defer cancelWork()
	const workerCount = 4
	for worker := range workerCount {
		workers.Go(func() {
			for i := worker; i < seed.ExperimentRecordCount && work.Err() == nil; i += workerCount {
				// Finish in-flight identities before a reset clears their traces and accounts.
				taskCtx, cancel := context.WithTimeout(context.WithoutCancel(work), 45*time.Second)
				err := r.runIdentity(taskCtx, prefix, i)
				cancel()
				if err != nil {
					errOnce.Do(func() {
						firstErr = err
						cancelWork()
					})
					return
				}
				r.mu.Lock()
				r.status.Completed++
				r.emit("experiment_progress")
				r.mu.Unlock()
			}
		})
	}
	workers.Wait()
	return firstErr
}

func (r *Runner) runIdentity(ctx context.Context, prefix string, i int) (err error) {
	recordID := seed.ExperimentRecord(i).RecordID
	taskID := flagsmith.ExperimentIdentity(recordID)
	record, err := r.store.GetRecord(ctx, recordID)
	if err != nil {
		return fmt.Errorf("%s: read synthetic workload failed", taskID)
	}
	run := db.AgentRun{
		RunID: prefix + taskID, Source: "experiment", Status: "running", TaskID: taskID,
		RecordID: recordID, AgentID: "finance-bot", Tier: record.Tier, Env: record.Env,
		RequestMessage: "Run synthetic transfer workload",
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "breaker-experiment", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint: r.endpoint, DisableStandaloneSSE: true,
		HTTPClient: &http.Client{Transport: identityTransport{
			"X-Run-Id": {run.RunID}, "X-Task-Id": {taskID}, "X-Record-Id": {recordID},
			"X-Agent-Id": {run.AgentID}, "X-Env": {run.Env},
			"X-Trait-Experiment-Cohort": {flagsmith.ExperimentTransferCohort},
		}},
	}, nil)
	if err != nil {
		return fmt.Errorf("%s: connect to MCP gateway failed", taskID)
	}
	defer session.Close()

	if err := r.store.UpsertAgentRun(ctx, run); err != nil {
		return fmt.Errorf("%s: create run failed", taskID)
	}
	defer func() {
		if err != nil {
			finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if updateErr := r.store.UpdateAgentRun(finish, run.RunID, nil, "error"); updateErr != nil {
				err = errors.Join(err, errors.New("mark failed experiment run failed"))
			}
		}
	}()

	if _, err := callTool(ctx, session, "read_data", map[string]any{"record_id": recordID}); err != nil {
		return fmt.Errorf("%s: %w", taskID, err)
	}
	blocked, err := callTool(ctx, session, "transfer_funds", map[string]any{"record_id": recordID, "amount": record.Amount})
	if err != nil {
		return fmt.Errorf("%s: %w", taskID, err)
	}
	status, message := "completed", "Synthetic transfer confirmed."
	if blocked {
		status, message = "escalated", "Synthetic transfer blocked and escalated for review."
	}
	if _, err := callTool(ctx, session, "send_message", map[string]any{"task_id": taskID, "message": message}); err != nil {
		return fmt.Errorf("%s: %w", taskID, err)
	}
	if err := r.store.UpdateAgentRun(ctx, run.RunID, &message, status); err != nil {
		return fmt.Errorf("%s: update run status failed", taskID)
	}
	return nil
}

func callTool(ctx context.Context, session *sdk.ClientSession, name string, args map[string]any) (bool, error) {
	result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil || result == nil {
		return false, fmt.Errorf("%s MCP call failed", name)
	}
	if !result.IsError {
		return false, nil
	}
	payload, _ := result.StructuredContent.(map[string]any)
	if payload["blocked"] == true {
		if payload["decision"] == "BLOCKED_EVALUATION_ERROR" {
			return false, fmt.Errorf("%s policy evaluation failed", name)
		}
		return true, nil
	}
	return false, fmt.Errorf("%s upstream returned a tool error", name)
}

type identityTransport http.Header

func (h identityTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	copy := req.Clone(req.Context())
	for name, values := range h {
		copy.Header.Set(name, values[0])
	}
	return http.DefaultTransport.RoundTrip(copy)
}
