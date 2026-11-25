package db

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestStore(t *testing.T) {
	databaseURL := os.Getenv("DATABASE_URL")
	explicitURL := databaseURL != ""
	if !explicitURL {
		databaseURL = "postgres://breaker:breaker@localhost:5439/breaker?sslmode=disable"
	}

	connectCtx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	base, err := New(connectCtx, databaseURL)
	cancel()
	if err != nil {
		// An explicit URL asks for integration coverage, so connection failures
		// must fail the test. Skip only when the local default is unavailable.
		var connectionError *pgconn.ConnectError
		if !explicitURL && errors.As(err, &connectionError) {
			t.Skipf("local Breaker Postgres unavailable: %v", err)
		}
		t.Fatal(err)
	}
	t.Cleanup(base.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	schemaName := "breaker_test_" + rand.Text()
	schemaIdentifier := pgx.Identifier{schemaName}.Sanitize()
	_, err = base.pool.Exec(ctx, "CREATE SCHEMA "+schemaIdentifier)
	requireOK(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := base.pool.Exec(ctx, "DROP SCHEMA "+schemaIdentifier+" CASCADE"); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})

	poolConfig := base.pool.Config()
	poolConfig.ConnConfig.RuntimeParams["search_path"] = schemaIdentifier
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	requireOK(t, err)
	store := &Store{pool: pool}
	t.Cleanup(store.Close)

	t.Run("migration is idempotent", func(t *testing.T) {
		requireOK(t, store.Migrate(ctx))
		requireOK(t, store.Migrate(ctx))
	})

	t.Run("orders", func(t *testing.T) {
		order := Order{OrderID: "order-1", CustomerName: "Test Customer", CustomerTier: "vip",
			ItemName: "Test Item", Amount: 0.30, Status: "paid"}
		requireOK(t, store.UpsertOrder(ctx, order))
		order.CustomerTier = "standard"
		requireOK(t, store.UpsertOrder(ctx, order))
		got, err := store.GetOrder(ctx, order.OrderID)
		requireOK(t, err)
		if got != order {
			t.Fatalf("GetOrder() = %+v, want %+v", got, order)
		}
		orders, err := store.ListOrders(ctx)
		requireOK(t, err)
		if len(orders) != 1 || orders[0] != order {
			t.Fatalf("ListOrders() = %+v", orders)
		}

		_, err = store.ApplyRefund(ctx, order.OrderID, 0.10)
		requireOK(t, err)
		refunded, err := store.ApplyRefund(ctx, order.OrderID, 0.20)
		requireOK(t, err)
		if refunded.RefundedAmount != 0.30 {
			t.Fatalf("refunded amount = %v, want 0.30", refunded.RefundedAmount)
		}
		if _, err := store.ApplyRefund(ctx, order.OrderID, 0.01); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("refund beyond order total returned %v, want pgx.ErrNoRows", err)
		}
		cancelled, err := store.CancelOrder(ctx, order.OrderID)
		requireOK(t, err)
		if cancelled.Status != "cancelled" || cancelled.RefundedAmount != 0.30 {
			t.Fatalf("CancelOrder() = %+v", cancelled)
		}
	})

	t.Run("runs and tool calls", func(t *testing.T) {
		run := AgentRun{RunID: "run-1", Source: "live", TicketID: "ticket-1", OrderID: "order-1",
			CustomerTier: "vip", CustomerMessage: "Please cancel", Status: "running"}
		requireOK(t, store.UpsertAgentRun(ctx, run))
		seeded := run
		seeded.RunID = "run-2"
		seeded.Source = "seeded"
		requireOK(t, store.UpsertAgentRun(ctx, seeded))

		call := ToolCall{RunID: run.RunID, StepIndex: 2, ToolName: "get_order", Decision: "allowed",
			ArgumentsJSON: json.RawMessage(`{"order_id":"order-1"}`), ResolvedTraitsJSON: json.RawMessage("{}"),
			ResponseJSON: json.RawMessage("{}")}
		secondID, err := store.InsertToolCall(ctx, call)
		requireOK(t, err)
		call.StepIndex = 1
		firstID, err := store.InsertToolCall(ctx, call)
		requireOK(t, err)
		gotCall, err := store.GetToolCall(ctx, secondID)
		requireOK(t, err)
		var arguments map[string]string
		requireOK(t, json.Unmarshal(gotCall.ArgumentsJSON, &arguments))
		if gotCall.StepIndex != 2 || arguments["order_id"] != run.OrderID || gotCall.PolicySnapshotJSON != nil {
			t.Fatalf("GetToolCall() = %+v, arguments = %v", gotCall, arguments)
		}

		reply := "Order cancelled."
		requireOK(t, store.UpdateAgentRun(ctx, run.RunID, &reply, "completed"))
		runs, err := store.ListRunsWithCalls(ctx, "live")
		requireOK(t, err)
		if len(runs) != 1 || runs[0].RunID != run.RunID || runs[0].Status != "completed" ||
			runs[0].FinalReply == nil || *runs[0].FinalReply != reply {
			t.Fatalf("ListRunsWithCalls(live) = %+v", runs)
		}
		calls := runs[0].Calls
		if len(calls) != 2 || calls[0].ID != firstID || calls[1].ID != secondID {
			t.Fatalf("expected calls in step order, got %+v", calls)
		}
		requireOK(t, store.DeleteLiveRuns(ctx))
		if _, err := store.GetToolCall(ctx, secondID); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("deleted run's tool call lookup returned %v, want pgx.ErrNoRows", err)
		}
		runs, err = store.ListRunsWithCalls(ctx, "")
		requireOK(t, err)
		if len(runs) != 1 || runs[0].RunID != seeded.RunID || runs[0].Calls == nil || len(runs[0].Calls) != 0 {
			t.Fatalf("expected the seeded run with an empty call list, got %+v", runs)
		}
	})

	t.Run("policy deployments", func(t *testing.T) {
		deployment := PolicyDeployment{Prompt: "Limit refunds", Summary: "Refund guard", Rationale: "Test policy",
			OpsJSON: json.RawMessage("[]"), BeforeSnapshotJSON: json.RawMessage("{}"),
			WhatIfSummaryJSON: json.RawMessage("{}"), Status: "applied"}
		id, err := store.InsertPolicyDeployment(ctx, deployment)
		requireOK(t, err)
		deployments, err := store.ListPolicyDeployments(ctx)
		requireOK(t, err)
		if len(deployments) != 1 || deployments[0].ID != id || deployments[0].Status != "applied" {
			t.Fatalf("ListPolicyDeployments() = %+v", deployments)
		}
		requireOK(t, store.MarkDeploymentRolledBack(ctx, id))
		rolledBack, err := store.GetPolicyDeployment(ctx, id)
		requireOK(t, err)
		if rolledBack.Status != "rolled_back" || rolledBack.RolledBackAt == nil {
			t.Fatalf("expected rollback status and timestamp, got %+v", rolledBack)
		}
		requireOK(t, store.MarkDeploymentRolledBack(ctx, id))
		again, err := store.GetPolicyDeployment(ctx, id)
		requireOK(t, err)
		if again.RolledBackAt == nil || !rolledBack.RolledBackAt.Equal(*again.RolledBackAt) {
			t.Fatalf("rolling back twice changed timestamp from %v to %v", rolledBack.RolledBackAt, again.RolledBackAt)
		}
	})
}

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
