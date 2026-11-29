package db

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestNewRedactsInvalidDatabaseURL(t *testing.T) {
	const secret = "super-secret-db-password"
	_, err := New(t.Context(), "postgres://breaker:"+secret+"@127.0.0.1:invalid/breaker")
	if err == nil {
		t.Fatal("expected invalid DATABASE_URL error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("database error leaked password: %v", err)
	}

	// Ping failures must also avoid echoing username/password/DSN details.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, pingErr := New(ctx, "postgres://secret-user:"+secret+"@127.0.0.1:1/secret-db?sslmode=disable")
	if pingErr == nil {
		t.Fatal("expected ping failure")
	}
	if !errors.Is(pingErr, ErrDatabaseConnect) && !errors.Is(pingErr, context.DeadlineExceeded) {
		t.Fatalf("unexpected ping error: %v", pingErr)
	}
	for _, leaked := range []string{"secret-user", secret, "secret-db"} {
		if strings.Contains(pingErr.Error(), leaked) {
			t.Fatalf("database ping error leaked %q: %v", leaked, pingErr)
		}
	}
}

func isolatedStore(t *testing.T) (*Store, context.Context) {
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
		if !explicitURL && (errors.Is(err, ErrDatabaseConnect) || errors.As(err, &connectionError)) {
			t.Skipf("local Breaker Postgres unavailable: %v", err)
		}
		t.Fatal(err)
	}
	t.Cleanup(base.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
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
	requireOK(t, store.Migrate(ctx))
	return store, ctx
}

func TestStore(t *testing.T) {
	t.Run("migration is idempotent", func(t *testing.T) {
		store, ctx := isolatedStore(t)
		requireOK(t, store.Migrate(ctx))
		requireOK(t, store.Migrate(ctx))
	})

	t.Run("ops records", func(t *testing.T) {
		store, ctx := isolatedStore(t)
		order := OpsRecord{RecordID: "order-1", Kind: "account", Env: "prod", OwnerName: "Test Customer", Tier: "vip",
			Title: "Test Item", Amount: 0.30, Status: "paid"}
		requireOK(t, store.InsertRecordIfMissing(ctx, order))
		duplicate := order
		duplicate.Tier = "standard"
		requireOK(t, store.InsertRecordIfMissing(ctx, duplicate))
		got, err := store.GetRecord(ctx, order.RecordID)
		requireOK(t, err)
		if got != order {
			t.Fatalf("GetRecord() = %+v, want %+v", got, order)
		}
		orders, err := store.ListRecords(ctx)
		requireOK(t, err)
		if len(orders) != 1 || orders[0] != order {
			t.Fatalf("ListRecords() = %+v", orders)
		}

		_, err = store.ApplyTransfer(ctx, order.RecordID, 0.10)
		requireOK(t, err)
		transferred, err := store.ApplyTransfer(ctx, order.RecordID, 0.20)
		requireOK(t, err)
		if transferred.TransferredAmount != 0.30 || transferred.Status != "settled" {
			t.Fatalf("transferred amount = %v, want 0.30", transferred.TransferredAmount)
		}
		if _, err := store.ApplyTransfer(ctx, order.RecordID, 0.01); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("transfer beyond order total returned %v, want pgx.ErrNoRows", err)
		}
		if _, err := store.MarkInfraModified(ctx, order.RecordID); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("infra action accepted an account: %v", err)
		}
		service := OpsRecord{RecordID: "service-1", Kind: "service", Tier: "standard", Env: "staging", Status: "active"}
		requireOK(t, store.InsertRecordIfMissing(ctx, service))
		updated, err := store.MarkInfraModified(ctx, service.RecordID)
		requireOK(t, err)
		if updated.Status != "updated" {
			t.Fatalf("MarkInfraModified() = %+v", updated)
		}
		if _, err := store.ApplyTransfer(ctx, service.RecordID, 1); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("transfer accepted a service: %v", err)
		}
	})

	t.Run("runs and tool calls", func(t *testing.T) {
		store, ctx := isolatedStore(t)
		run := AgentRun{RunID: "run-1", Source: "live", TaskID: "ticket-1", RecordID: "order-1",
			Tier: "vip", RequestMessage: "Inspect the record", Status: "running"}
		requireOK(t, store.UpsertAgentRun(ctx, run))
		seeded := run
		seeded.RunID = "run-2"
		seeded.Source = "seeded"
		requireOK(t, store.UpsertAgentRun(ctx, seeded))

		call := ToolCall{RunID: run.RunID, StepIndex: 2, ToolName: "read_data", Decision: "allowed",
			ArgumentsJSON: json.RawMessage(`{"record_id":"order-1"}`), ResolvedTraitsJSON: json.RawMessage("{}"),
			ResponseJSON: json.RawMessage("{}"), DependencyKind: "independent"}
		secondID, err := store.InsertToolCall(ctx, call)
		requireOK(t, err)
		stepOne := 1
		call.StepIndex = 1
		call.DependencyKind = ""
		firstID, err := store.InsertToolCall(ctx, call)
		requireOK(t, err)
		depCall := ToolCall{RunID: run.RunID, StepIndex: 3, ToolName: "send_message", Decision: "allowed",
			ArgumentsJSON: json.RawMessage(`{"record_id":"order-1"}`), ResolvedTraitsJSON: json.RawMessage("{}"),
			ResponseJSON: json.RawMessage("{}"), DependencyKind: "dependent", DependsOnStep: &stepOne}
		thirdID, err := store.InsertToolCall(ctx, depCall)
		requireOK(t, err)
		gotFirst, err := getToolCall(ctx, store, firstID)
		requireOK(t, err)
		if gotFirst.DependencyKind != "unknown" || gotFirst.DependsOnStep != nil {
			t.Fatalf("expected default dependency metadata, got %+v", gotFirst)
		}
		gotCall, err := getToolCall(ctx, store, secondID)
		requireOK(t, err)
		var arguments map[string]string
		requireOK(t, json.Unmarshal(gotCall.ArgumentsJSON, &arguments))
		if gotCall.StepIndex != 2 || arguments["record_id"] != run.RecordID || gotCall.PolicySnapshotJSON != nil ||
			gotCall.DependencyKind != "independent" || gotCall.DependsOnStep != nil {
			t.Fatalf("getToolCall() = %+v, arguments = %v", gotCall, arguments)
		}
		gotDep, err := getToolCall(ctx, store, thirdID)
		requireOK(t, err)
		if gotDep.DependencyKind != "dependent" || gotDep.DependsOnStep == nil || *gotDep.DependsOnStep != stepOne {
			t.Fatalf("expected dependent metadata, got %+v", gotDep)
		}

		reply := "Record inspected."
		requireOK(t, store.UpdateAgentRun(ctx, run.RunID, &reply, "completed"))
		runs, err := store.ListRecentRunsWithCalls(ctx, "live", MaxReplayRuns)
		requireOK(t, err)
		if len(runs) != 1 || runs[0].RunID != run.RunID || runs[0].Status != "completed" ||
			runs[0].FinalReply == nil || *runs[0].FinalReply != reply {
			t.Fatalf("ListRecentRunsWithCalls(live) = %+v", runs)
		}
		calls := runs[0].Calls
		if len(calls) != 3 || calls[0].ID != firstID || calls[1].ID != secondID || calls[2].ID != thirdID ||
			calls[0].DependencyKind != "unknown" || calls[0].DependsOnStep != nil ||
			calls[1].DependencyKind != "independent" || calls[1].DependsOnStep != nil ||
			calls[2].DependencyKind != "dependent" || calls[2].DependsOnStep == nil || *calls[2].DependsOnStep != stepOne {
			t.Fatalf("expected calls in step order with dependency metadata, got %+v", calls)
		}
		deleteLiveRuns(t, ctx, store)
		if _, err := getToolCall(ctx, store, secondID); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("deleted run's tool call lookup returned %v, want pgx.ErrNoRows", err)
		}
		runs, err = store.ListRecentRunsWithCalls(ctx, "", MaxReplayRuns)
		requireOK(t, err)
		if len(runs) != 1 || runs[0].RunID != seeded.RunID || runs[0].Calls == nil || len(runs[0].Calls) != 0 {
			t.Fatalf("expected the seeded run with an empty call list, got %+v", runs)
		}
	})

	t.Run("migration upgrades legacy schema and enforces source isolation", func(t *testing.T) {
		store, ctx := isolatedStore(t)
		requireOK(t, store.UpsertAgentRun(ctx, AgentRun{RunID: "run-2", Source: "seeded", Status: "completed"}))
		_, err := store.executor().Exec(ctx, `ALTER TABLE agent_runs DROP CONSTRAINT agent_runs_source_valid;
			ALTER TABLE agent_runs ADD CONSTRAINT agent_runs_source_check CHECK (source IN ('seeded','live'));
			ALTER TABLE tool_calls DROP COLUMN dependency_kind, DROP COLUMN depends_on_step, DROP COLUMN policy_revision;
			ALTER TABLE policy_deployments DROP COLUMN effective_policy_revision`)
		requireOK(t, err)
		requireOK(t, store.Migrate(ctx))
		requireOK(t, store.Migrate(ctx))

		run := AgentRun{RunID: "live-check-1", Source: "live", RecordID: "REC-1001", Status: "running"}
		call := ToolCall{ToolName: "transfer_funds", Decision: "ALLOWED",
			ArgumentsJSON: json.RawMessage("{}"), ResolvedTraitsJSON: json.RawMessage("{}"), ResponseJSON: json.RawMessage("{}")}
		requireOK(t, store.RecordRunToolCall(ctx, run, &call, func(count int) error { return nil }))
		got, err := getToolCall(ctx, store, call.ID)
		requireOK(t, err)
		if got.DependencyKind != "unknown" {
			t.Fatalf("expected default dependency_kind=unknown, got %+v", got)
		}
		if err := store.UpsertAgentRun(ctx, AgentRun{RunID: run.RunID, Source: "seeded", Status: "running"}); err == nil {
			t.Fatal("run ID was reused across sources")
		}
		for source, want := range map[string]int{"": 2, "seeded": 1, "live": 1, "all": 2, "unknown": 0} {
			runs, err := store.ListRecentRunsWithCalls(ctx, source, MaxReplayRuns)
			requireOK(t, err)
			if len(runs) != want {
				t.Fatalf("source %q returned %+v, want %d runs", source, runs, want)
			}
		}
		deleteLiveRuns(t, ctx, store)
		if _, err := getToolCall(ctx, store, call.ID); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("deleted live tool call lookup = %v", err)
		}
	})

	t.Run("policy deployments", func(t *testing.T) {
		store, ctx := isolatedStore(t)
		deployment := PolicyDeployment{Prompt: "Limit transfers", Summary: "Transfer guard", Rationale: "Test policy",
			OpsJSON: json.RawMessage("[]"), BeforeSnapshotJSON: json.RawMessage("{}"),
			WhatIfSummaryJSON: json.RawMessage("{}"), Status: "applied"}
		id, err := store.InsertPolicyDeployment(ctx, deployment)
		requireOK(t, err)
		deployments, err := store.ListPolicyDeployments(ctx)
		requireOK(t, err)
		if len(deployments) != 1 || deployments[0].ID != id || deployments[0].Status != "applied" || deployments[0].ApprovalMode != "human_approved" {
			t.Fatalf("ListPolicyDeployments() = %+v", deployments)
		}
		autoDeployment := PolicyDeployment{Prompt: "Auto-guard standard transfers", Summary: "Standard cap", Rationale: "Automated guard",
			OpsJSON: json.RawMessage("[]"), BeforeSnapshotJSON: json.RawMessage("{}"),
			WhatIfSummaryJSON: json.RawMessage("{}"), Status: "applied", ApprovalMode: "autonomous_guard"}
		autoID, err := store.InsertPolicyDeployment(ctx, autoDeployment)
		requireOK(t, err)
		gotAuto, err := store.GetPolicyDeployment(ctx, autoID)
		requireOK(t, err)
		if gotAuto.ApprovalMode != "autonomous_guard" {
			t.Fatalf("GetPolicyDeployment(auto) approval_mode = %q, want autonomous_guard", gotAuto.ApprovalMode)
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

	t.Run("policy reviews lifecycle and deployment linkage", func(t *testing.T) {
		store, ctx := isolatedStore(t)
		rev1 := PolicyReview{
			Prompt:              "Cap standard transfers at $50",
			Summary:             "Standard cap $50",
			Rationale:           "Prevent large unreviewed transfers",
			OpsJSON:             json.RawMessage(`[{"type":"upsert_segment_override","feature_name":"policy_transfer_funds"}]`),
			BaselineEnvRevision: "base-rev-1",
			TraceFingerprint:    "trace-fp-1",
			ReviewedCallIDs:     []int64{101, 102},
			ReportJSON:          json.RawMessage(`{"total_calls":15,"blocked_count":2}`),
			ReportHash:          "report-hash-1",
		}
		rev1ID, err := store.InsertPolicyReview(ctx, rev1)
		requireOK(t, err)

		got1, err := store.GetPolicyReview(ctx, rev1ID)
		requireOK(t, err)
		if got1.ID != rev1ID || got1.Status != "pending" || got1.BaselineEnvRevision != "base-rev-1" ||
			got1.TraceFingerprint != "trace-fp-1" || got1.ReportHash != "report-hash-1" ||
			len(got1.ReviewedCallIDs) != 2 || got1.ReviewedCallIDs[0] != 101 || got1.ReviewedCallIDs[1] != 102 ||
			got1.ReviewedBy != nil || got1.SupersededByReviewID != nil || got1.DeploymentID != nil || got1.DecidedAt != nil {
			t.Fatalf("GetPolicyReview(rev1) = %+v", got1)
		}

		rev2 := rev1
		rev2.ReviewedCallIDs = nil
		rev2.BaselineEnvRevision = "base-rev-2"
		rev2.ReportHash = "report-hash-2"
		rev2ID, err := store.InsertPolicyReview(ctx, rev2)
		requireOK(t, err)

		reviews, err := store.ListPolicyReviews(ctx)
		requireOK(t, err)
		if len(reviews) != 2 || reviews[0].ID != rev2ID || reviews[1].ID != rev1ID {
			t.Fatalf("ListPolicyReviews() order mismatch: %+v", reviews)
		}

		// Supersede rev1 with rev2.
		requireOK(t, store.MarkPolicyReviewSuperseded(ctx, rev1ID, rev2ID))
		superseded, err := store.GetPolicyReview(ctx, rev1ID)
		requireOK(t, err)
		if superseded.Status != "superseded" || superseded.SupersededByReviewID == nil || *superseded.SupersededByReviewID != rev2ID || superseded.DecidedAt == nil {
			t.Fatalf("superseded review mismatch: %+v", superseded)
		}
		// Immutable: superseded review cannot be published or superseded again.
		if err := store.MarkPolicyReviewPublishing(ctx, rev1ID, 1, "alice@ops"); !errors.Is(err, ErrReviewNotPending) {
			t.Fatalf("publishing superseded review returned %v, want ErrReviewNotPending", err)
		}

		// Aborted publish attempt transitions deployment to failed and restores review to pending.
		abortDep := PolicyDeployment{
			Prompt:             rev2.Prompt,
			Summary:            rev2.Summary,
			Rationale:          rev2.Rationale,
			OpsJSON:            rev2.OpsJSON,
			BeforeSnapshotJSON: json.RawMessage(`[]`),
			WhatIfSummaryJSON:  rev2.ReportJSON,
			Status:             "publishing",
			ApprovalMode:       "human_approved",
			ReviewID:           &rev2ID,
			ApprovedBy:         "naman@ops",
		}
		abortDepID, err := store.InsertPolicyDeployment(ctx, abortDep)
		requireOK(t, err)
		requireOK(t, store.MarkPolicyReviewPublishing(ctx, rev2ID, abortDepID, "naman@ops"))

		publishingRev, err := store.GetPolicyReview(ctx, rev2ID)
		requireOK(t, err)
		if publishingRev.Status != "publishing" || publishingRev.DeploymentID == nil || *publishingRev.DeploymentID != abortDepID ||
			publishingRev.ReviewedBy == nil || *publishingRev.ReviewedBy != "naman@ops" {
			t.Fatalf("publishing review mismatch: %+v", publishingRev)
		}

		requireOK(t, store.AbortPublishingDeployment(ctx, abortDepID, rev2ID))
		abortedDep, err := store.GetPolicyDeployment(ctx, abortDepID)
		requireOK(t, err)
		if abortedDep.Status != "failed" {
			t.Fatalf("aborted deployment status = %q, want failed", abortedDep.Status)
		}
		restoredRev, err := store.GetPolicyReview(ctx, rev2ID)
		requireOK(t, err)
		if restoredRev.Status != "pending" || restoredRev.DeploymentID != nil || restoredRev.ReviewedBy != nil {
			t.Fatalf("restored review mismatch after abort: %+v", restoredRev)
		}

		// Publish and finalize rev2 via the production two-phase lifecycle.
		dep := abortDep
		depID, err := store.InsertPolicyDeployment(ctx, dep)
		requireOK(t, err)
		requireOK(t, store.MarkPolicyReviewPublishing(ctx, rev2ID, depID, "naman@ops"))

		publishedAt := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
		requireOK(t, store.FinalizePublishingDeployment(
			ctx, depID, rev2ID,
			json.RawMessage(`[{"type":"set_environment_default","feature_name":"policy_transfer_funds"}]`),
			json.RawMessage(`{"id":17,"api_key":"k"}`),
			"rev-final-1",
			"naman@ops",
			publishedAt,
		))

		approved, err := store.GetPolicyReview(ctx, rev2ID)
		requireOK(t, err)
		if approved.Status != "approved" || approved.ReviewedBy == nil || *approved.ReviewedBy != "naman@ops" ||
			approved.DeploymentID == nil || *approved.DeploymentID != depID || approved.DecidedAt == nil {
			t.Fatalf("approved review mismatch: %+v", approved)
		}
		gotDep, err := store.GetPolicyDeployment(ctx, depID)
		requireOK(t, err)
		if gotDep.Status != "applied" || gotDep.ReviewID == nil || *gotDep.ReviewID != rev2ID ||
			gotDep.ApprovedBy != "naman@ops" || gotDep.EffectivePolicyRevision != "rev-final-1" ||
			gotDep.PublishedAt == nil || !gotDep.PublishedAt.Equal(publishedAt) {
			t.Fatalf("linked deployment mismatch: %+v", gotDep)
		}
		// Immutable: approved review cannot be superseded or re-published.
		if err := store.MarkPolicyReviewSuperseded(ctx, rev2ID, rev1ID); !errors.Is(err, ErrReviewNotPending) {
			t.Fatalf("superseding approved review returned %v, want ErrReviewNotPending", err)
		}
		if err := store.MarkPolicyReviewPublishing(ctx, rev2ID, depID, "naman@ops"); !errors.Is(err, ErrReviewNotPending) {
			t.Fatalf("re-publishing approved review returned %v, want ErrReviewNotPending", err)
		}
		if err := store.MarkPolicyReviewPublishing(ctx, 9999999, depID, "bob@ops"); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("publishing missing review returned %v, want pgx.ErrNoRows", err)
		}
	})

	t.Run("ListRunsByCallIDs freezes exact calls across new runs and new steps", func(t *testing.T) {
		store, ctx := isolatedStore(t)
		t1 := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
		t2 := t1.Add(time.Minute)
		t3 := t2.Add(time.Minute)
		requireOK(t, store.UpsertAgentRun(ctx, AgentRun{RunID: "freeze-run-1", Source: "live", Status: "running", CreatedAt: t1}))
		requireOK(t, store.UpsertAgentRun(ctx, AgentRun{RunID: "freeze-run-2", Source: "live", Status: "completed", CreatedAt: t2}))

		makeCall := func(runID string, step int, tool string) int64 {
			id, err := store.InsertToolCall(ctx, ToolCall{
				RunID: runID, StepIndex: step, ToolName: tool, Decision: "ALLOWED",
				ArgumentsJSON: json.RawMessage(`{}`), ResolvedTraitsJSON: json.RawMessage(`{}`), ResponseJSON: json.RawMessage(`{}`),
			})
			requireOK(t, err)
			return id
		}
		c1 := makeCall("freeze-run-1", 1, "read_data")
		c2 := makeCall("freeze-run-1", 2, "transfer_funds")
		c3 := makeCall("freeze-run-2", 1, "send_message")

		frozenIDs := []int64{c1, c2, c3}

		// Add both a brand-new run and a brand-new step onto an existing frozen run.
		requireOK(t, store.UpsertAgentRun(ctx, AgentRun{RunID: "freeze-run-3", Source: "live", Status: "completed", CreatedAt: t3}))
		_ = makeCall("freeze-run-3", 1, "transfer_funds")
		_ = makeCall("freeze-run-1", 3, "send_message")

		recent2, err := store.ListRecentRunsWithCalls(ctx, "", 2)
		requireOK(t, err)
		if len(recent2) != 2 || recent2[0].RunID != "freeze-run-3" || recent2[1].RunID != "freeze-run-2" {
			t.Fatalf("ListRecentRunsWithCalls(2) = %+v", recent2)
		}

		// SQL-level call cap trims total calls across runs without aggregating unbounded calls.
		boundedCalls, err := store.ListRecentRunsWithCallsBounded(ctx, "", 10, 2)
		requireOK(t, err)
		totalCalls := 0
		for _, r := range boundedCalls {
			totalCalls += len(r.Calls)
		}
		if totalCalls != 2 || len(boundedCalls) != 3 ||
			boundedCalls[0].RunID != "freeze-run-3" || len(boundedCalls[0].Calls) != 1 ||
			boundedCalls[1].RunID != "freeze-run-2" || len(boundedCalls[1].Calls) != 1 ||
			boundedCalls[2].RunID != "freeze-run-1" || len(boundedCalls[2].Calls) != 0 {
			t.Fatalf("ListRecentRunsWithCallsBounded(maxCalls=2) = %+v (totalCalls=%d)", boundedCalls, totalCalls)
		}

		frozen, err := store.ListRunsByCallIDs(ctx, frozenIDs)
		requireOK(t, err)
		if len(frozen) != 2 ||
			frozen[0].RunID != "freeze-run-2" || len(frozen[0].Calls) != 1 || frozen[0].Calls[0].ID != c3 ||
			frozen[1].RunID != "freeze-run-1" || len(frozen[1].Calls) != 2 || frozen[1].Calls[0].ID != c1 || frozen[1].Calls[1].ID != c2 {
			t.Fatalf("ListRunsByCallIDs() returned unexpected runs/calls: %+v", frozen)
		}

		empty, err := store.ListRunsByCallIDs(ctx, nil)
		requireOK(t, err)
		if empty == nil || len(empty) != 0 {
			t.Fatalf("ListRunsByCallIDs(nil) = %+v, want empty slice", empty)
		}
	})

	t.Run("policy revision attribution and ListLiveCallsByRevisionSince", func(t *testing.T) {
		store, ctx := isolatedStore(t)
		t0 := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
		t1 := t0.Add(1 * time.Minute)
		t2 := t0.Add(2 * time.Minute)
		t3 := t0.Add(3 * time.Minute)

		depID, err := store.InsertPolicyDeployment(ctx, PolicyDeployment{
			Prompt: "Block prod purge", Summary: "Block prod", Rationale: "Safety",
			OpsJSON: json.RawMessage(`[]`), BeforeSnapshotJSON: json.RawMessage(`[]`),
			WhatIfSummaryJSON: json.RawMessage(`{}`), Status: "applied",
			EffectivePolicyRevision: "rev-synced", DeployedEnvJSON: json.RawMessage(`{"id":17,"api_key":"k"}`),
		})
		requireOK(t, err)
		dep, err := store.GetPolicyDeployment(ctx, depID)
		requireOK(t, err)
		if dep.EffectivePolicyRevision != "rev-synced" || len(dep.DeployedEnvJSON) == 0 {
			t.Fatalf("deployment was not stored with its revision and snapshot: %+v", dep)
		}

		requireOK(t, store.UpsertAgentRun(ctx, AgentRun{
			RunID: "seeded-ignored", Source: "seeded", AgentID: "ops-agent", Env: "prod", Tier: "standard", Status: "completed", CreatedAt: t0,
		}))
		requireOK(t, store.UpsertAgentRun(ctx, AgentRun{
			RunID: "live-since-1", Source: "live", AgentID: "ops-agent", Env: "prod", Tier: "standard", TaskID: "task-9", RecordID: "REC-9", Status: "completed", CreatedAt: t0,
		}))

		insertTimedCall := func(runID string, step int, tool, decision, rev string, createdAt time.Time) int64 {
			var id int64
			err := store.executor().QueryRow(ctx, `
				INSERT INTO tool_calls (
					run_id, step_index, tool_name, arguments_json, resolved_traits_json, decision,
					response_json, dependency_kind, policy_revision, created_at
				) VALUES ($1, $2, $3, '{}'::jsonb, '{}'::jsonb, $4, '{}'::jsonb, 'independent', $5, $6)
				RETURNING id`, runID, step, tool, decision, rev, createdAt).Scan(&id)
			requireOK(t, err)
			return id
		}

		_ = insertTimedCall("seeded-ignored", 1, "purge_cache", "ALLOWED", "rev-synced", t2)
		_ = insertTimedCall("live-since-1", 1, "purge_cache", "ALLOWED", "rev-old", t0)
		c1 := insertTimedCall("live-since-1", 2, "purge_cache", "BLOCKED_REMOTE_CONFIG", "rev-synced", t1)
		c2 := insertTimedCall("live-since-1", 3, "post_incident_update", "ALLOWED", "rev-synced", t2)
		_ = insertTimedCall("live-since-1", 5, "purge_cache", "ALLOWED", "rev-other", t3.Add(time.Second))
		c3 := insertTimedCall("live-since-1", 4, "read_cache_status", "ALLOWED", "rev-synced", t3)

		observed, err := store.ListLiveCallsByRevisionSince(ctx, t1, "rev-synced", 10)
		requireOK(t, err)
		if len(observed) != 3 || observed[0].ID != c3 || observed[1].ID != c2 || observed[2].ID != c1 {
			t.Fatalf("ListLiveCallsByRevisionSince() = %+v", observed)
		}
		if observed[0].PolicyRevision != "rev-synced" || observed[0].AgentID != "ops-agent" ||
			observed[0].Env != "prod" || observed[0].Tier != "standard" ||
			observed[0].TaskID != "task-9" || observed[0].RecordID != "REC-9" {
			t.Fatalf("observed call missing run context or revision: %+v", observed[0])
		}

		bounded, err := store.ListLiveCallsByRevisionSince(ctx, t1, "rev-synced", 2)
		requireOK(t, err)
		if len(bounded) != 2 || bounded[0].ID != c3 || bounded[1].ID != c2 {
			t.Fatalf("bounded ListLiveCallsByRevisionSince(limit=2) = %+v", bounded)
		}
	})
}

func getToolCall(ctx context.Context, store *Store, id int64) (ToolCall, error) {
	return queryOne[ToolCall](ctx, store, `
		SELECT id, run_id, step_index, tool_name, arguments_json, resolved_traits_json, decision,
			block_reason, matched_flag, matched_segment, policy_snapshot_json, response_json,
			dependency_kind, depends_on_step, policy_revision, created_at
		FROM tool_calls WHERE id = $1`, id)
}

func deleteLiveRuns(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	_, err := store.executor().Exec(ctx, "DELETE FROM agent_runs WHERE source = 'live'")
	requireOK(t, err)
}

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
