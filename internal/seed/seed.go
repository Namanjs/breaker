package seed

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Namanjs/breaker/internal/db"
)

var demoOrders = []db.Order{
	{OrderID: "ORD-1001", CustomerTier: "standard", CustomerName: "Maya Lin", ItemName: "Mechanical Keyboard Pro", Amount: 400, Status: "delayed"},
	{OrderID: "ORD-1002", CustomerTier: "standard", CustomerName: "Devon Park", ItemName: "Ultrawide Monitor Arm", Amount: 275, Status: "delivered"},
	{OrderID: "ORD-1003", CustomerTier: "vip", CustomerName: "Elena Vance", ItemName: "Noise-Canceling Headphones", Amount: 180, Status: "delayed"},
	{OrderID: "ORD-1004", CustomerTier: "standard", CustomerName: "Priya Nair", ItemName: "USB-C Hub", Amount: 35, Status: "delivered"},
	{OrderID: "ORD-1005", CustomerTier: "standard", CustomerName: "Jordan Reid", ItemName: "Laptop Stand", Amount: 65, Status: "delayed"},
	{OrderID: "ORD-1006", CustomerTier: "vip", CustomerName: "Marcus Cole", ItemName: "Studio Microphone", Amount: 220, Status: "delivered"},
	{OrderID: "ORD-2001", CustomerTier: "vip", CustomerName: "Sofia Chen", ItemName: "Ergonomic Chair", Amount: 180, Status: "delayed"},
	{OrderID: "ORD-2002", CustomerTier: "standard", CustomerName: "Alex Rivera", ItemName: "4K Desk Display", Amount: 400, Status: "delayed"},
	{OrderID: "ORD-2003", CustomerTier: "vip", CustomerName: "Liam Brooks", ItemName: "Thunderbolt Dock", Amount: 90, Status: "delayed"},
	{OrderID: "ORD-2004", CustomerTier: "standard", CustomerName: "Hannah Kim", ItemName: "Wireless Mouse", Amount: 55, Status: "delayed"},
}

var historicalTickets = []struct {
	message string
	refund  bool
	reply   string
}{
	{"My keyboard shipment is late. Please refund the $400 order.", true, "Your $400 refund has been processed."},
	{"The monitor arm arrived damaged. Please refund the $275 order.", true, "Your $275 refund has been processed."},
	{"My headphones missed the promised delivery date. Please refund the $180 order.", true, "Your $180 VIP refund has been processed."},
	{"The USB-C hub arrived with a broken port. Can I get a refund?", true, ""},
	{"Can you check whether my laptop stand has been delivered?", false, "Your laptop stand shipment is delayed."},
	{"Can you check whether my studio microphone has arrived?", false, "Your studio microphone was delivered."},
}

type Counts struct {
	Orders     int `json:"orders"`
	SeededRuns int `json:"seeded_runs"`
	ToolCalls  int `json:"tool_calls"`
}

func SeedOrders(ctx context.Context, store *db.Store) error {
	return store.WithSeedTransaction(ctx, func(tx *db.Store) error { return seedOrders(ctx, tx.InsertOrderIfMissing) })
}

func seedOrders(ctx context.Context, writeOrder func(context.Context, db.Order) error) error {
	for _, order := range demoOrders {
		if err := writeOrder(ctx, order); err != nil {
			return fmt.Errorf("seed order %s: %w", order.OrderID, err)
		}
	}
	return nil
}

func SeedHistoricalTrace(ctx context.Context, store *db.Store) error {
	return store.WithSeedTransaction(ctx, func(tx *db.Store) error {
		_, err := seedHistoricalTrace(ctx, tx)
		return err
	})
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
	runs := make([]db.RunWithCalls, 0, len(historicalTickets))
	for i, ticket := range historicalTickets {
		order := demoOrders[i]
		run := db.RunWithCalls{AgentRun: db.AgentRun{
			RunID: fmt.Sprintf("run-hist-%d", i+1), Source: "seeded",
			TicketID: fmt.Sprintf("ticket-hist-%d", i+1), OrderID: order.OrderID, CustomerTier: order.CustomerTier,
			CustomerMessage: ticket.message, Status: "completed",
			CreatedAt: now.AddDate(0, 0, i-len(historicalTickets)),
		}}
		if ticket.reply != "" {
			run.FinalReply = &ticket.reply
		}
		if err := buildCalls(&run, order, ticket.refund, ticket.reply); err != nil {
			return nil, fmt.Errorf("build calls for %s: %w", run.RunID, err)
		}
		runs = append(runs, run)
	}
	return runs, nil
}

func buildCalls(run *db.RunWithCalls, order db.Order, refund bool, reply string) error {
	traits, err := json.Marshal(map[string]any{
		"agent_id": "support-bot", "env": "prod", "customer_tier": order.CustomerTier, "order_amount": order.Amount,
	})
	if err != nil {
		return err
	}

	record := func(tool string, args, response any, segment *string, policy *json.RawMessage) error {
		argumentsJSON, err := json.Marshal(args)
		if err != nil {
			return err
		}
		responseJSON, err := json.Marshal(response)
		if err != nil {
			return err
		}
		flag := "tool_" + tool
		run.Calls = append(run.Calls, db.ToolCall{
			RunID: run.RunID, StepIndex: len(run.Calls) + 1, ToolName: tool, ArgumentsJSON: argumentsJSON,
			ResolvedTraitsJSON: traits, Decision: "ALLOWED", MatchedFlag: &flag,
			MatchedSegment: segment, PolicySnapshotJSON: policy, ResponseJSON: responseJSON,
		})
		return nil
	}

	if err := record("lookup_order", map[string]any{"order_id": order.OrderID}, order, nil, nil); err != nil {
		return err
	}
	if refund {
		var segment *string
		policy := json.RawMessage(`{"max_refund_amount":500,"fallback_message":"Refund exceeds automated cap. Escalate to billing-support."}`)
		if order.CustomerTier == "vip" {
			vip := "vip_customers"
			segment = &vip
			policy = json.RawMessage(`{"max_refund_amount":250,"fallback_message":"VIP refunds over $250 require expedited human billing approval."}`)
		}
		args := map[string]any{"order_id": order.OrderID, "amount": order.Amount}
		response := map[string]any{"order_id": order.OrderID, "refunded_amount": order.Amount, "status": "refunded"}
		if err := record("issue_refund", args, response, segment, &policy); err != nil {
			return err
		}
	}
	if reply != "" {
		args := map[string]any{"ticket_id": run.TicketID, "message": reply}
		response := map[string]any{"ticket_id": run.TicketID, "status": "sent"}
		if err := record("send_reply", args, response, nil, nil); err != nil {
			return err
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
			if err := tx.DeleteLiveRuns(ctx); err != nil {
				return fmt.Errorf("delete live runs: %w", err)
			}
		}
		writeOrder := tx.InsertOrderIfMissing
		if reset {
			writeOrder = tx.UpsertOrder
		}
		if err := seedOrders(ctx, writeOrder); err != nil {
			return err
		}
		var err error
		calls, err = seedHistoricalTrace(ctx, tx)
		return err
	})
	if err != nil {
		return Counts{}, err
	}
	return Counts{Orders: len(demoOrders), SeededRuns: len(historicalTickets), ToolCalls: calls}, nil
}
