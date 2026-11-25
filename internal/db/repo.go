package db

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
)

type Order struct {
	OrderID        string  `json:"order_id"`
	CustomerName   string  `json:"customer_name"`
	CustomerTier   string  `json:"customer_tier"`
	ItemName       string  `json:"item_name"`
	Amount         float64 `json:"amount"`
	Status         string  `json:"status"`
	RefundedAmount float64 `json:"refunded_amount"`
}

type AgentRun struct {
	RunID           string    `json:"run_id"`
	Source          string    `json:"source"`
	TicketID        string    `json:"ticket_id"`
	OrderID         string    `json:"order_id"`
	CustomerTier    string    `json:"customer_tier"`
	CustomerMessage string    `json:"customer_message"`
	FinalReply      *string   `json:"final_reply"`
	Status          string    `json:"status"`
	CreatedAt       time.Time `json:"created_at"`
}

type ToolCall struct {
	ID                 int64            `json:"id"`
	RunID              string           `json:"run_id"`
	StepIndex          int              `json:"step_index"`
	ToolName           string           `json:"tool_name"`
	ArgumentsJSON      json.RawMessage  `json:"arguments_json"`
	ResolvedTraitsJSON json.RawMessage  `json:"resolved_traits_json"`
	Decision           string           `json:"decision"`
	BlockReason        *string          `json:"block_reason"`
	MatchedFlag        *string          `json:"matched_flag"`
	MatchedSegment     *string          `json:"matched_segment"`
	PolicySnapshotJSON *json.RawMessage `json:"policy_snapshot_json"`
	ResponseJSON       json.RawMessage  `json:"response_json"`
	CreatedAt          time.Time        `json:"created_at"`
}

type RunWithCalls struct {
	AgentRun
	Calls []ToolCall `json:"calls"`
}

type PolicyDeployment struct {
	ID                 int64           `json:"id"`
	Prompt             string          `json:"prompt"`
	Summary            string          `json:"summary"`
	Rationale          string          `json:"rationale"`
	OpsJSON            json.RawMessage `json:"ops_json"`
	BeforeSnapshotJSON json.RawMessage `json:"before_snapshot_json"`
	WhatIfSummaryJSON  json.RawMessage `json:"what_if_summary_json"`
	Status             string          `json:"status"`
	CreatedAt          time.Time       `json:"created_at"`
	RolledBackAt       *time.Time      `json:"rolled_back_at"`
}

const orderColumns = "order_id, customer_name, customer_tier, item_name, amount, status, refunded_amount"
const runColumns = "run_id, source, ticket_id, order_id, customer_tier, customer_message, final_reply, status, created_at"
const callColumns = `id, run_id, step_index, tool_name, arguments_json, resolved_traits_json, decision,
	block_reason, matched_flag, matched_segment, policy_snapshot_json, response_json, created_at`
const deploymentColumns = `id, prompt, summary, rationale, ops_json, before_snapshot_json, what_if_summary_json,
	status, created_at, rolled_back_at`

func (s *Store) UpsertOrder(ctx context.Context, order Order) error {
	return s.insertOrder(ctx, order, `DO UPDATE SET
			customer_name = EXCLUDED.customer_name,
			customer_tier = EXCLUDED.customer_tier,
			item_name = EXCLUDED.item_name,
			amount = EXCLUDED.amount,
			status = EXCLUDED.status,
			refunded_amount = EXCLUDED.refunded_amount`)
}

func (s *Store) InsertOrderIfMissing(ctx context.Context, order Order) error {
	return s.insertOrder(ctx, order, "DO NOTHING")
}

func (s *Store) insertOrder(ctx context.Context, order Order, onConflict string) error {
	_, err := s.executor().Exec(ctx, `
		INSERT INTO orders (`+orderColumns+`) VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (order_id) `+onConflict,
		order.OrderID, order.CustomerName, order.CustomerTier, order.ItemName, order.Amount, order.Status, order.RefundedAmount)
	return err
}

func (s *Store) GetOrder(ctx context.Context, orderID string) (Order, error) {
	return queryOne[Order](ctx, s, "SELECT "+orderColumns+" FROM orders WHERE order_id = $1", orderID)
}

func (s *Store) ListOrders(ctx context.Context) ([]Order, error) {
	return queryMany[Order](ctx, s, "SELECT "+orderColumns+" FROM orders ORDER BY order_id")
}

// ApplyRefund returns pgx.ErrNoRows if the order is missing or has too little left to refund.
func (s *Store) ApplyRefund(ctx context.Context, orderID string, amount float64) (Order, error) {
	if amount <= 0 || math.IsNaN(amount) || math.IsInf(amount, 0) {
		return Order{}, errors.New("refund amount must be positive and finite")
	}

	// Check and update in one statement so concurrent refunds can't exceed the order total.
	// Use decimal arithmetic so values such as 0.10 + 0.20 compare equal to 0.30.
	return queryOne[Order](ctx, s, `
		UPDATE orders
		SET refunded_amount = refunded_amount::numeric + $2::double precision::numeric
		WHERE order_id = $1 AND refunded_amount::numeric + $2::double precision::numeric <= amount::numeric
		RETURNING `+orderColumns, orderID, amount)
}

func (s *Store) CancelOrder(ctx context.Context, orderID string) (Order, error) {
	return queryOne[Order](ctx, s, `
		UPDATE orders SET status = 'cancelled' WHERE order_id = $1 RETURNING `+orderColumns, orderID)
}

func (s *Store) UpsertAgentRun(ctx context.Context, run AgentRun) error {
	var createdAt *time.Time
	if !run.CreatedAt.IsZero() {
		createdAt = &run.CreatedAt
	}
	_, err := s.executor().Exec(ctx, `
		INSERT INTO agent_runs (`+runColumns+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, COALESCE($9, NOW()))
		ON CONFLICT (run_id) DO UPDATE SET
			source = EXCLUDED.source,
			ticket_id = EXCLUDED.ticket_id,
			order_id = EXCLUDED.order_id,
			customer_tier = EXCLUDED.customer_tier,
			customer_message = EXCLUDED.customer_message,
			final_reply = EXCLUDED.final_reply,
			status = EXCLUDED.status`,
		run.RunID, run.Source, run.TicketID, run.OrderID, run.CustomerTier, run.CustomerMessage, run.FinalReply, run.Status, createdAt)
	return err
}

func (s *Store) UpdateAgentRun(ctx context.Context, runID string, finalReply *string, status string) error {
	result, err := s.executor().Exec(ctx, "UPDATE agent_runs SET final_reply = $2, status = $3 WHERE run_id = $1", runID, finalReply, status)
	if err == nil && result.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}

func (s *Store) InsertToolCall(ctx context.Context, call ToolCall) (int64, error) {
	var id int64
	err := s.executor().QueryRow(ctx, `
		INSERT INTO tool_calls (
			run_id, step_index, tool_name, arguments_json, resolved_traits_json, decision,
			block_reason, matched_flag, matched_segment, policy_snapshot_json, response_json
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		RETURNING id`,
		call.RunID, call.StepIndex, call.ToolName, call.ArgumentsJSON, call.ResolvedTraitsJSON, call.Decision,
		call.BlockReason, call.MatchedFlag, call.MatchedSegment, call.PolicySnapshotJSON, call.ResponseJSON).Scan(&id)
	return id, err
}

// ListRunsWithCalls accepts an empty source filter to return all runs.
func (s *Store) ListRunsWithCalls(ctx context.Context, sourceFilter string) ([]RunWithCalls, error) {
	return queryMany[RunWithCalls](ctx, s, `
		SELECT `+runColumns+`,
			COALESCE((
				SELECT jsonb_agg(to_jsonb(call) ORDER BY call.step_index, call.id)
				FROM tool_calls AS call WHERE call.run_id = run.run_id
			), '[]'::jsonb) AS calls
		FROM agent_runs AS run
		WHERE $1 = '' OR run.source = $1
		ORDER BY run.created_at DESC, run.run_id`, sourceFilter)
}

func (s *Store) GetToolCall(ctx context.Context, id int64) (ToolCall, error) {
	return queryOne[ToolCall](ctx, s, "SELECT "+callColumns+" FROM tool_calls WHERE id = $1", id)
}

func (s *Store) DeleteLiveRuns(ctx context.Context) error {
	_, err := s.executor().Exec(ctx, "DELETE FROM agent_runs WHERE source = 'live'")
	return err
}

func (s *Store) InsertPolicyDeployment(ctx context.Context, deployment PolicyDeployment) (int64, error) {
	var id int64
	err := s.executor().QueryRow(ctx, `
		INSERT INTO policy_deployments (
			prompt, summary, rationale, ops_json, before_snapshot_json, what_if_summary_json, status, rolled_back_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id`, deployment.Prompt, deployment.Summary, deployment.Rationale, deployment.OpsJSON,
		deployment.BeforeSnapshotJSON, deployment.WhatIfSummaryJSON, deployment.Status, deployment.RolledBackAt).Scan(&id)
	return id, err
}

func (s *Store) ListPolicyDeployments(ctx context.Context) ([]PolicyDeployment, error) {
	return queryMany[PolicyDeployment](ctx, s, "SELECT "+deploymentColumns+" FROM policy_deployments ORDER BY created_at DESC, id DESC")
}

func (s *Store) GetPolicyDeployment(ctx context.Context, id int64) (PolicyDeployment, error) {
	return queryOne[PolicyDeployment](ctx, s, "SELECT "+deploymentColumns+" FROM policy_deployments WHERE id = $1", id)
}

func (s *Store) MarkDeploymentRolledBack(ctx context.Context, id int64) error {
	result, err := s.executor().Exec(ctx, `
		UPDATE policy_deployments
		SET status = 'rolled_back', rolled_back_at = COALESCE(rolled_back_at, NOW())
		WHERE id = $1`, id)
	if err == nil && result.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}

func queryOne[T any](ctx context.Context, s *Store, sql string, args ...any) (T, error) {
	rows, err := s.executor().Query(ctx, sql, args...)
	if err != nil {
		var zero T
		return zero, err
	}
	return pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[T])
}

func queryMany[T any](ctx context.Context, s *Store, sql string, args ...any) ([]T, error) {
	rows, err := s.executor().Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[T])
}

func (s *Store) DeleteSeededRuns(ctx context.Context) error {
	_, err := s.executor().Exec(ctx, "DELETE FROM agent_runs WHERE source = 'seeded'")
	return err
}

// RecordRunToolCall serializes gateway calls within a run so the budget check
// and step allocation see every previously recorded call.
func (s *Store) RecordRunToolCall(ctx context.Context, run AgentRun, call *ToolCall, execute func(recorded int) error) error {
	return pgx.BeginFunc(ctx, s.executor(), func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_runs (run_id, source, ticket_id, order_id, customer_tier, customer_message, status)
			VALUES ($1, 'live', $2, $3, $4, '', 'running') ON CONFLICT (run_id) DO NOTHING`,
			run.RunID, run.TicketID, run.OrderID, run.CustomerTier)
		if err != nil {
			return err
		}
		var lockedRunID string
		err = tx.QueryRow(ctx, "SELECT run_id FROM agent_runs WHERE run_id = $1 FOR UPDATE", run.RunID).Scan(&lockedRunID)
		if err != nil {
			return err
		}
		var count int
		err = tx.QueryRow(ctx, `
			SELECT COUNT(*), COALESCE(MAX(step_index), 0) + 1 FROM tool_calls WHERE run_id = $1`,
			run.RunID).Scan(&count, &call.StepIndex)
		if err != nil {
			return err
		}
		if err := execute(count); err != nil {
			return err
		}
		call.RunID = run.RunID
		store := &Store{pool: s.pool, tx: tx}
		call.ID, err = store.InsertToolCall(ctx, *call)
		return err
	})
}
