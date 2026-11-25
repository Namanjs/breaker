package seed

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/Namanjs/breaker/internal/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestSeedAll(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	store := isolatedStore(t, ctx)
	requireOK(t, store.Migrate(ctx))

	wantCounts := Counts{Orders: 10, SeededRuns: 6, ToolCalls: 15}
	for attempt := range 2 {
		counts, err := SeedAll(ctx, store)
		requireOK(t, err)
		if counts != wantCounts {
			t.Fatalf("attempt %d returned %+v, want %+v", attempt+1, counts, wantCounts)
		}
		verifySeed(t, ctx, store)
	}

	t.Run("setup preserves live activity and reset clears it", func(t *testing.T) {
		_, err := store.ApplyRefund(ctx, "ORD-2001", 180)
		requireOK(t, err)
		requireOK(t, store.UpsertAgentRun(ctx, db.AgentRun{
			RunID: "live-1", TicketID: "ticket-live-1", OrderID: "ORD-2001",
			Source: "live", CustomerTier: "vip", CustomerMessage: "Refund my chair", Status: "completed",
		}))
		_, err = store.InsertToolCall(ctx, db.ToolCall{
			RunID: "live-1", StepIndex: 1, ToolName: "issue_refund", Decision: "ALLOWED",
			ArgumentsJSON: json.RawMessage(`{"amount":180}`), ResolvedTraitsJSON: json.RawMessage(`{}`),
			ResponseJSON: json.RawMessage(`{}`),
		})
		requireOK(t, err)
		_, err = SeedAll(ctx, store)
		requireOK(t, err)
		order, err := store.GetOrder(ctx, "ORD-2001")
		requireOK(t, err)
		runs, err := store.ListRunsWithCalls(ctx, "live")
		requireOK(t, err)
		if order.RefundedAmount != 180 || len(runs) != 1 || len(runs[0].Calls) != 1 {
			t.Fatal("setup changed existing live activity")
		}

		for range 2 {
			counts, err := ResetDemo(ctx, store)
			requireOK(t, err)
			if counts != wantCounts {
				t.Fatalf("reset returned %+v, want %+v", counts, wantCounts)
			}
			runs, err = store.ListRunsWithCalls(ctx, "live")
			requireOK(t, err)
			if len(runs) != 0 {
				t.Fatal("reset left live runs")
			}
			verifySeed(t, ctx, store)
		}
	})
}

func verifySeed(t *testing.T, ctx context.Context, store *db.Store) {
	t.Helper()
	orders, err := store.ListOrders(ctx)
	requireOK(t, err)
	if !slices.Equal(orders, demoOrders) {
		t.Fatalf("unexpected seeded orders: %+v", orders)
	}
	runs, err := store.ListRunsWithCalls(ctx, "seeded")
	requireOK(t, err)
	if len(runs) != 6 {
		t.Fatalf("expected six seeded runs, got %d", len(runs))
	}
	wantSteps := [][]string{
		{"lookup_order", "issue_refund", "send_reply"},
		{"lookup_order", "issue_refund", "send_reply"},
		{"lookup_order", "issue_refund", "send_reply"},
		{"lookup_order", "issue_refund"},
		{"lookup_order", "send_reply"},
		{"lookup_order", "send_reply"},
	}
	slices.SortFunc(runs, func(a, b db.RunWithCalls) int {
		return cmp.Compare(a.RunID, b.RunID)
	})
	callCount := 0
	for i, run := range runs {
		order := orders[i]
		if run.RunID != fmt.Sprintf("run-hist-%d", i+1) || run.TicketID != fmt.Sprintf("ticket-hist-%d", i+1) ||
			run.OrderID != order.OrderID || run.Status != "completed" || len(run.Calls) != len(wantSteps[i]) {
			t.Fatalf("unexpected run at index %d: %+v", i, run)
		}
		for step, call := range run.Calls {
			callCount++
			if call.StepIndex != step+1 || call.ToolName != wantSteps[i][step] ||
				call.Decision != "ALLOWED" || call.MatchedFlag == nil || *call.MatchedFlag != "tool_"+call.ToolName {
				t.Fatalf("unexpected tool call: %+v", call)
			}
			var traits, args, response map[string]any
			requireOK(t, json.Unmarshal(call.ResolvedTraitsJSON, &traits))
			requireOK(t, json.Unmarshal(call.ArgumentsJSON, &args))
			requireOK(t, json.Unmarshal(call.ResponseJSON, &response))
			if traits["agent_id"] != "support-bot" || traits["env"] != "prod" || traits["customer_tier"] != order.CustomerTier ||
				traits["order_amount"] != order.Amount || len(response) == 0 {
				t.Fatalf("unexpected traits or response for %s step %d: %v, %v", run.RunID, call.StepIndex, traits, response)
			}
			switch call.ToolName {
			case "lookup_order":
				if args["order_id"] != order.OrderID || response["order_id"] != order.OrderID {
					t.Fatalf("lookup does not reference %s", order.OrderID)
				}
			case "issue_refund":
				if args["amount"] != order.Amount || args["order_id"] != order.OrderID ||
					response["refunded_amount"] != order.Amount || call.PolicySnapshotJSON == nil {
					t.Fatalf("wrong refund for %s: %v, %v", order.OrderID, args, response)
				}
				if order.CustomerTier == "vip" && (call.MatchedSegment == nil || *call.MatchedSegment != "vip_customers") {
					t.Fatal("VIP refund is missing its matched segment")
				}
			case "send_reply":
				if args["ticket_id"] != run.TicketID || run.FinalReply == nil ||
					args["message"] != *run.FinalReply || response["status"] != "sent" {
					t.Fatalf("unexpected reply for %s: %v, %v", run.TicketID, args, response)
				}
			}
		}
	}
	if callCount != 15 {
		t.Fatalf("expected 15 tool calls, got %d", callCount)
	}
}

func isolatedStore(t *testing.T, ctx context.Context) *db.Store {
	t.Helper()
	databaseURL, explicit := os.LookupEnv("DATABASE_URL")
	if databaseURL == "" {
		databaseURL = "postgres://breaker:breaker@localhost:5439/breaker?sslmode=disable"
		explicit = false
	}
	connectCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	conn, err := pgx.Connect(connectCtx, databaseURL)
	cancel()
	var connectErr *pgconn.ConnectError
	if !explicit && errors.As(err, &connectErr) {
		t.Skipf("local Breaker Postgres unavailable: %v", err)
	}
	requireOK(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	name := "breaker_seed_" + rand.Text()
	identifier := pgx.Identifier{name}.Sanitize()
	_, err = conn.Exec(ctx, "CREATE SCHEMA "+identifier)
	requireOK(t, err)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(cleanup, "DROP SCHEMA "+identifier+" CASCADE"); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})
	scoped, err := url.Parse(databaseURL)
	requireOK(t, err)
	params := scoped.Query()
	params.Set("search_path", identifier)
	scoped.RawQuery = params.Encode()
	store, err := db.New(ctx, scoped.String())
	requireOK(t, err)
	t.Cleanup(store.Close)
	return store
}

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
