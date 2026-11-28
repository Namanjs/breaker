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

func TestHistoricalTraceDependencies(t *testing.T) {
	runs, err := HistoricalTrace(time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC))
	requireOK(t, err)
	if len(runs) != 6 {
		t.Fatalf("expected 6 seeded runs, got %d", len(runs))
	}
	wantDeps := []struct {
		tool   string
		kind   string
		depOn  *int
	}{
		// run-hist-1: REC-1001
		{"read_data", "independent", nil},
		{"transfer_funds", "dependent", intPtr(1)},
		{"send_message", "dependent", intPtr(2)},
		// run-hist-2: REC-1002
		{"read_data", "independent", nil},
		{"transfer_funds", "dependent", intPtr(1)},
		{"send_message", "dependent", intPtr(2)},
		// run-hist-3: REC-1003
		{"read_data", "independent", nil},
		{"transfer_funds", "dependent", intPtr(1)},
		{"send_message", "dependent", intPtr(2)},
		// run-hist-4: REC-1004 (no reply)
		{"read_data", "independent", nil},
		{"transfer_funds", "dependent", intPtr(1)},
		// run-hist-5: SVC-1005 (no transfer)
		{"read_data", "independent", nil},
		{"send_message", "dependent", intPtr(1)},
		// run-hist-6: SVC-1006 (no transfer)
		{"read_data", "independent", nil},
		{"send_message", "dependent", intPtr(1)},
	}
	idx := 0
	for _, run := range runs {
		for _, call := range run.Calls {
			want := wantDeps[idx]
			idx++
			if call.ToolName != want.tool || call.DependencyKind != want.kind ||
				(call.DependsOnStep == nil) != (want.depOn == nil) ||
				(call.DependsOnStep != nil && *call.DependsOnStep != *want.depOn) {
				t.Fatalf("run %s step %d = (%s, %s, %v), want (%s, %s, %v)",
					run.RunID, call.StepIndex, call.ToolName, call.DependencyKind, call.DependsOnStep,
					want.tool, want.kind, want.depOn)
			}
		}
	}
	if idx != 15 {
		t.Fatalf("expected 15 calls, got %d", idx)
	}
}

func intPtr(v int) *int { return &v }

func TestSeedAll(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	store := isolatedStore(t, ctx)
	requireOK(t, store.Migrate(ctx))

	wantCounts := Counts{Records: 10, SeededRuns: 6, ToolCalls: 15}
	for attempt := range 2 {
		counts, err := SeedAll(ctx, store)
		requireOK(t, err)
		if counts != wantCounts {
			t.Fatalf("attempt %d returned %+v, want %+v", attempt+1, counts, wantCounts)
		}
		verifySeed(t, ctx, store)
	}

	t.Run("setup preserves live activity and reset clears it", func(t *testing.T) {
		_, err := store.ApplyTransfer(ctx, "REC-2001", 180)
		requireOK(t, err)
		requireOK(t, store.UpsertAgentRun(ctx, db.AgentRun{
			RunID: "live-1", TaskID: "task-live-1", RecordID: "REC-2001",
			Source: "live", Tier: "vip", RequestMessage: "Transfer my chair", Status: "completed",
		}))
		_, err = store.InsertToolCall(ctx, db.ToolCall{
			RunID: "live-1", StepIndex: 1, ToolName: "transfer_funds", Decision: "ALLOWED",
			ArgumentsJSON: json.RawMessage(`{"amount":180}`), ResolvedTraitsJSON: json.RawMessage(`{}`),
			ResponseJSON: json.RawMessage(`{}`),
		})
		requireOK(t, err)
		_, err = SeedAll(ctx, store)
		requireOK(t, err)
		order, err := store.GetRecord(ctx, "REC-2001")
		requireOK(t, err)
		runs, err := store.ListRunsWithCalls(ctx, "live")
		requireOK(t, err)
		if order.TransferredAmount != 180 || len(runs) != 1 || len(runs[0].Calls) != 1 {
			t.Fatal("setup changed existing live activity")
		}

		requireOK(t, ResetExperimentRecords(ctx, store))
		for i := range ExperimentRecordCount {
			want := ExperimentRecord(i)
			record, err := store.GetRecord(ctx, want.RecordID)
			requireOK(t, err)
			if record.Tier != want.Tier || record.Env != want.Env || record.Amount != want.Amount {
				t.Fatalf("unexpected synthetic account: %+v", record)
			}
		}
		_, err = store.ApplyTransfer(ctx, "EXP-3001", 35)
		requireOK(t, err)
		requireOK(t, store.UpsertAgentRun(ctx, db.AgentRun{
			RunID: "experiment-1", RecordID: "EXP-3001", Source: "experiment", Status: "completed",
		}))
		order, err = store.GetRecord(ctx, "REC-2001")
		requireOK(t, err)
		if order.TransferredAmount != 180 {
			t.Fatal("experiment record reset changed a demo account")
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
			runs, err = store.ListRunsWithCalls(ctx, "experiment")
			requireOK(t, err)
			record, err := store.GetRecord(ctx, "EXP-3001")
			requireOK(t, err)
			if len(runs) != 0 || record.TransferredAmount != 0 || record.Status != "active" {
				t.Fatal("reset left experiment activity")
			}
			verifySeed(t, ctx, store)
		}
	})
}

func verifySeed(t *testing.T, ctx context.Context, store *db.Store) {
	t.Helper()
	orders, err := store.ListRecords(ctx)
	requireOK(t, err)
	expected := slices.Clone(demoRecords)
	slices.SortFunc(expected, func(a, b db.OpsRecord) int { return cmp.Compare(a.RecordID, b.RecordID) })
	if !slices.Equal(orders, expected) {
		t.Fatalf("unexpected seeded orders: %+v", orders)
	}
	runs, err := store.ListRunsWithCalls(ctx, "seeded")
	requireOK(t, err)
	if len(runs) != 6 {
		t.Fatalf("expected six seeded runs, got %d", len(runs))
	}
	wantSteps := [][]string{
		{"read_data", "transfer_funds", "send_message"},
		{"read_data", "transfer_funds", "send_message"},
		{"read_data", "transfer_funds", "send_message"},
		{"read_data", "transfer_funds"},
		{"read_data", "send_message"},
		{"read_data", "send_message"},
	}
	slices.SortFunc(runs, func(a, b db.RunWithCalls) int {
		return cmp.Compare(a.RunID, b.RunID)
	})
	callCount := 0
	for i, run := range runs {
		order := demoRecords[i]
		agentID := "finance-bot"
		if i >= 4 {
			agentID = "infra-bot"
		}
		if run.RunID != fmt.Sprintf("run-hist-%d", i+1) || run.TaskID != fmt.Sprintf("task-hist-%d", i+1) ||
			run.RecordID != order.RecordID || run.AgentID != agentID || run.Env != order.Env || run.Tier != order.Tier || run.Status != "completed" || len(run.Calls) != len(wantSteps[i]) {
			t.Fatalf("unexpected run at index %d: %+v", i, run)
		}
		for step, call := range run.Calls {
			callCount++
			flag := "tool_" + call.ToolName
			if call.ToolName == "transfer_funds" {
				flag = "policy_transfer_funds"
			}
			if call.StepIndex != step+1 || call.ToolName != wantSteps[i][step] ||
				call.Decision != "ALLOWED" || call.MatchedFlag == nil || *call.MatchedFlag != flag {
				t.Fatalf("unexpected tool call: %+v", call)
			}
			var traits, args, response map[string]any
			requireOK(t, json.Unmarshal(call.ResolvedTraitsJSON, &traits))
			requireOK(t, json.Unmarshal(call.ArgumentsJSON, &args))
			requireOK(t, json.Unmarshal(call.ResponseJSON, &response))
			if traits["agent_id"] != agentID || traits["env"] != order.Env || traits["resource_kind"] != order.Kind || traits["account_tier"] != order.Tier ||
				traits["amount"] != order.Amount || len(response) == 0 {
				t.Fatalf("unexpected traits or response for %s step %d: %v, %v", run.RunID, call.StepIndex, traits, response)
			}
			switch call.ToolName {
			case "read_data":
				if call.DependencyKind != "independent" || call.DependsOnStep != nil {
					t.Fatalf("unexpected dependency metadata on read_data for %s: %+v", run.RunID, call)
				}
				if args["record_id"] != order.RecordID || response["record_id"] != order.RecordID {
					t.Fatalf("lookup does not reference %s", order.RecordID)
				}
			case "transfer_funds":
				if call.DependencyKind != "dependent" || call.DependsOnStep == nil || *call.DependsOnStep != 1 {
					t.Fatalf("unexpected dependency metadata on transfer_funds for %s: %+v", run.RunID, call)
				}
				if args["amount"] != order.Amount || args["record_id"] != order.RecordID ||
					response["transferred_amount"] != order.Amount || call.PolicySnapshotJSON == nil {
					t.Fatalf("wrong transfer for %s: %v, %v", order.RecordID, args, response)
				}
				if order.Tier == "vip" && (call.MatchedSegment == nil || *call.MatchedSegment != "vip_accounts") {
					t.Fatal("VIP transfer is missing its matched segment")
				}
			case "send_message":
				wantDep := 1
				if slices.Contains(wantSteps[i], "transfer_funds") {
					wantDep = 2
				}
				if call.DependencyKind != "dependent" || call.DependsOnStep == nil || *call.DependsOnStep != wantDep {
					t.Fatalf("unexpected dependency metadata on send_message for %s: %+v", run.RunID, call)
				}
				if args["task_id"] != run.TaskID || run.FinalReply == nil ||
					args["message"] != *run.FinalReply || response["status"] != "sent" {
					t.Fatalf("unexpected reply for %s: %v, %v", run.TaskID, args, response)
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
