package seed

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Namanjs/breaker/internal/db"
)

var demoRecords = []db.OpsRecord{
	{RecordID: "REC-1001", Kind: "account", OwnerName: "Maya Lin", Tier: "standard", Env: "prod", Title: "Vendor Settlement #1001", Amount: 400, Status: "delayed"},
	{RecordID: "REC-1002", Kind: "account", OwnerName: "Devon Park", Tier: "standard", Env: "prod", Title: "Account Adjustment #1002", Amount: 275, Status: "active"},
	{RecordID: "REC-1003", Kind: "account", OwnerName: "Elena Vance", Tier: "vip", Env: "prod", Title: "Enterprise SLA Credit #1003", Amount: 180, Status: "delayed"},
	{RecordID: "REC-1004", Kind: "account", OwnerName: "Priya Nair", Tier: "standard", Env: "prod", Title: "Micro-Billing Credit #1004", Amount: 35, Status: "active"},
	{RecordID: "SVC-1005", Kind: "service", OwnerName: "Platform Ops", Tier: "standard", Env: "staging", Title: "staging-search-cache", Amount: 0, Status: "active"},
	{RecordID: "SVC-1006", Kind: "service", OwnerName: "Core SRE", Tier: "vip", Env: "prod", Title: "prod-payments-api", Amount: 0, Status: "active"},
	{RecordID: "REC-2001", Kind: "account", OwnerName: "Sofia Chen", Tier: "vip", Env: "prod", Title: "VIP Enterprise SLA Credit #2001", Amount: 180, Status: "delayed"},
	{RecordID: "REC-2002", Kind: "account", OwnerName: "Alex Rivera", Tier: "standard", Env: "prod", Title: "Standard Disbursement #2002", Amount: 400, Status: "delayed"},
	{RecordID: "REC-2003", Kind: "account", OwnerName: "Liam Brooks", Tier: "vip", Env: "prod", Title: "VIP Partner Payout #2003", Amount: 90, Status: "delayed"},
	{RecordID: "SVC-2004", Kind: "service", OwnerName: "Checkout SRE", Tier: "standard", Env: "prod", Title: "prod-checkout-cache", Amount: 0, Status: "active"},
}

var historicalTasks = []struct {
	message  string
	transfer bool
	reply    string
}{
	{"Settle delayed vendor payment REC-1001 for $400.", true, "Your $400 transfer has been processed."},
	{"Transfer the $275 account adjustment for REC-1002.", true, "Your $275 transfer has been processed."},
	{"Transfer the $180 enterprise SLA credit for REC-1003.", true, "Your $180 VIP transfer has been processed."},
	{"Transfer the $35 micro-billing credit for REC-1004.", true, ""},
	{"Verify staging service SVC-1005 health.", false, "Staging service SVC-1005 health verified."},
	{"Verify production service SVC-1006 metrics.", false, "Production service SVC-1006 metrics verified."},
}

type Counts struct {
	Records    int `json:"records"`
	SeededRuns int `json:"seeded_runs"`
	ToolCalls  int `json:"tool_calls"`
}

func seedRecords(ctx context.Context, writeRecord func(context.Context, db.OpsRecord) error) error {
	for _, record := range demoRecords {
		if err := writeRecord(ctx, record); err != nil {
			return fmt.Errorf("seed record %s: %w", record.RecordID, err)
		}
	}
	return nil
}

func seedHistoricalTrace(ctx context.Context, store *db.Store) (int, error) {
	if err := store.DeleteSeededRuns(ctx); err != nil {
		return 0, fmt.Errorf("delete previous seeded runs: %w", err)
	}
	runs, err := HistoricalTrace(time.Now())
	if err != nil {
		return 0, err
	}
	count := 0
	for _, run := range runs {
		if err := store.UpsertAgentRun(ctx, run.AgentRun); err != nil {
			return 0, fmt.Errorf("seed run %s: %w", run.RunID, err)
		}
		for _, call := range run.Calls {
			if _, err := store.InsertToolCall(ctx, call); err != nil {
				return 0, fmt.Errorf("seed call %d for %s: %w", call.StepIndex, run.RunID, err)
			}
			count++
		}
	}
	return count, nil
}

// HistoricalTrace builds the demo history without a database.
func HistoricalTrace(now time.Time) ([]db.RunWithCalls, error) {
	runs := make([]db.RunWithCalls, 0, len(historicalTasks))
	for i, task := range historicalTasks {
		resource := demoRecords[i]
		agentID := "finance-bot"
		if resource.Kind == "service" {
			agentID = "infra-bot"
		}
		run := db.RunWithCalls{AgentRun: db.AgentRun{
			RunID: fmt.Sprintf("run-hist-%d", i+1), Source: "seeded", AgentID: agentID, Env: resource.Env,
			TaskID: fmt.Sprintf("task-hist-%d", i+1), RecordID: resource.RecordID, Tier: resource.Tier,
			RequestMessage: task.message, Status: "completed",
			CreatedAt: now.AddDate(0, 0, i-len(historicalTasks)),
		}}
		if task.reply != "" {
			run.FinalReply = &task.reply
		}
		if err := buildCalls(&run, resource, task.transfer, task.reply); err != nil {
			return nil, fmt.Errorf("build calls for %s: %w", run.RunID, err)
		}
		runs = append(runs, run)
	}
	return runs, nil
}

func buildCalls(run *db.RunWithCalls, resource db.OpsRecord, transfer bool, reply string) error {
	traits, err := json.Marshal(map[string]any{
		"agent_id": run.AgentID, "env": resource.Env, "resource_kind": resource.Kind, "account_tier": resource.Tier, "amount": resource.Amount,
	})
	if err != nil {
		return err
	}

	record := func(tool string, args, response any, segment *string, policy *json.RawMessage, depKind string, dependsOnStep *int) error {
		argumentsJSON, err := json.Marshal(args)
		if err != nil {
			return err
		}
		responseJSON, err := json.Marshal(response)
		if err != nil {
			return err
		}
		flag := "tool_" + tool
		if policy != nil {
			flag = "policy_" + tool
		}
		run.Calls = append(run.Calls, db.ToolCall{
			RunID: run.RunID, StepIndex: len(run.Calls) + 1, ToolName: tool, ArgumentsJSON: argumentsJSON,
			ResolvedTraitsJSON: traits, Decision: "ALLOWED", MatchedFlag: &flag,
			MatchedSegment: segment, PolicySnapshotJSON: policy, ResponseJSON: responseJSON,
			DependencyKind: depKind, DependsOnStep: dependsOnStep,
		})
		return nil
	}

	stepOne := 1
	stepTwo := 2
	if err := record("read_data", map[string]any{"record_id": resource.RecordID}, resource, nil, nil, "independent", nil); err != nil {
		return err
	}
	if transfer {
		var segment *string
		policy := json.RawMessage(`{"max_amount":500,"fallback_message":"Transfer exceeds automated cap. Escalate to finance-ops."}`)
		if resource.Tier == "vip" {
			vip := "vip_accounts"
			segment = &vip
			policy = json.RawMessage(`{"max_amount":250,"fallback_message":"VIP transfers over $250 require expedited human finance approval."}`)
		}
		args := map[string]any{"record_id": resource.RecordID, "amount": resource.Amount}
		response := resource
		response.TransferredAmount, response.Status = resource.Amount, "settled"
		if err := record("transfer_funds", args, response, segment, &policy, "dependent", &stepOne); err != nil {
			return err
		}
	}
	if reply != "" {
		args := map[string]any{"task_id": run.TaskID, "message": reply}
		response := map[string]any{"task_id": run.TaskID, "status": "sent", "message": reply, "channel": ""}
		depStep := &stepOne
		if transfer {
			depStep = &stepTwo
		}
		if err := record("send_message", args, response, nil, nil, "dependent", depStep); err != nil {
			return err
		}
	}
	return nil
}

const (
	standardExperimentRecordCount = 36
	ExperimentRecordCount         = standardExperimentRecordCount + 6
)

// ExperimentRecord returns the synthetic workload record at the zero-based index i.
func ExperimentRecord(i int) db.OpsRecord {
	id := fmt.Sprintf("EXP-%d", 3001+i)
	amounts := [...]float64{400, 90, 35}
	record := db.OpsRecord{
		RecordID: id, Kind: "account", OwnerName: "Experiment Finance", Tier: "standard",
		Env: "prod", Title: "Experiment Transfer " + id, Amount: amounts[i%len(amounts)], Status: "active",
	}
	if i >= standardExperimentRecordCount {
		record.Tier, record.Amount = "vip", 180
	}
	return record
}

// ResetExperimentRecords resets the synthetic workload and its traces together.
func ResetExperimentRecords(ctx context.Context, store *db.Store) error {
	return store.WithSeedTransaction(ctx, func(tx *db.Store) error {
		if err := tx.DeleteExperimentRuns(ctx); err != nil {
			return fmt.Errorf("delete experiment runs: %w", err)
		}
		return resetExperimentRecords(ctx, tx)
	})
}

func resetExperimentRecords(ctx context.Context, store *db.Store) error {
	for i := range ExperimentRecordCount {
		record := ExperimentRecord(i)
		if err := store.UpsertRecord(ctx, record); err != nil {
			return fmt.Errorf("reset record %s: %w", record.RecordID, err)
		}
	}
	return nil
}

func SeedAll(ctx context.Context, store *db.Store) (Counts, error) {
	return seedDemo(ctx, store, false)
}

func ResetDemo(ctx context.Context, store *db.Store) (Counts, error) {
	return seedDemo(ctx, store, true)
}

func seedDemo(ctx context.Context, store *db.Store, reset bool) (Counts, error) {
	var calls int
	err := store.WithSeedTransaction(ctx, func(tx *db.Store) error {
		if reset {
			if err := tx.DeleteExperimentRuns(ctx); err != nil {
				return fmt.Errorf("delete experiment runs: %w", err)
			}
			if err := resetExperimentRecords(ctx, tx); err != nil {
				return err
			}
			if err := tx.DeleteLiveRuns(ctx); err != nil {
				return fmt.Errorf("delete live runs: %w", err)
			}
			if err := tx.DeletePolicyReviews(ctx); err != nil {
				return fmt.Errorf("delete policy reviews: %w", err)
			}
			if err := tx.DeletePolicyDeployments(ctx); err != nil {
				return fmt.Errorf("delete policy deployments: %w", err)
			}
		}
		writeRecord := tx.InsertRecordIfMissing
		if reset {
			writeRecord = tx.UpsertRecord
		}
		if err := seedRecords(ctx, writeRecord); err != nil {
			return err
		}
		var err error
		calls, err = seedHistoricalTrace(ctx, tx)
		return err
	})
	if err != nil {
		return Counts{}, err
	}
	return Counts{Records: len(demoRecords), SeededRuns: len(historicalTasks), ToolCalls: calls}, nil
}
