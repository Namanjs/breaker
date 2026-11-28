package mcp

import (
	"context"
	"errors"
	"strings"

	"github.com/Namanjs/breaker/internal/db"
	"github.com/jackc/pgx/v5"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type infraResult struct {
	db.OpsRecord
	Action string `json:"action"`
}

func RunStoreServer(ctx context.Context, store *db.Store) error {
	server := sdk.NewServer(&sdk.Implementation{Name: "breaker-store", Version: "1.0.0"}, nil)

	sdk.AddTool(server, &sdk.Tool{
		Name:        "read_data",
		Description: "Look up an account or service record by ID.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true},
	},
		func(ctx context.Context, _ *sdk.CallToolRequest, args struct {
			RecordID string `json:"record_id"`
		}) (*sdk.CallToolResult, db.OpsRecord, error) {
			record, err := store.GetRecord(ctx, args.RecordID)
			return nil, record, publicRecordError(err, "record not found")
		})
	sdk.AddTool(server, &sdk.Tool{Name: "transfer_funds", Description: "Transfer funds from an account's available balance."},
		func(ctx context.Context, _ *sdk.CallToolRequest, args struct {
			RecordID string  `json:"record_id"`
			Amount   float64 `json:"amount"`
			Reason   string  `json:"reason,omitempty"`
		}) (*sdk.CallToolResult, db.OpsRecord, error) {
			if args.Amount <= 0 {
				return nil, db.OpsRecord{}, errors.New("transfer amount must be positive")
			}
			record, err := store.ApplyTransfer(ctx, args.RecordID, args.Amount)
			return nil, record, publicRecordError(err, "account not found or transfer exceeds the remaining balance")
		})
	sdk.AddTool(server, &sdk.Tool{Name: "modify_infra", Description: "Apply an action to a service record."},
		func(ctx context.Context, _ *sdk.CallToolRequest, args struct {
			RecordID string `json:"record_id"`
			Action   string `json:"action"`
			Reason   string `json:"reason,omitempty"`
		}) (*sdk.CallToolResult, infraResult, error) {
			if strings.TrimSpace(args.Action) == "" {
				return nil, infraResult{}, errors.New("action is required")
			}
			record, err := store.MarkInfraModified(ctx, args.RecordID)
			return nil, infraResult{OpsRecord: record, Action: args.Action}, publicRecordError(err, "service not found")
		})
	sdk.AddTool(server, &sdk.Tool{Name: "send_message", Description: "Send a message about a task."},
		func(_ context.Context, _ *sdk.CallToolRequest, args struct {
			TaskID  string `json:"task_id"`
			Message string `json:"message"`
			Channel string `json:"channel,omitempty"`
		}) (*sdk.CallToolResult, map[string]string, error) {
			return nil, map[string]string{"task_id": args.TaskID, "status": "sent", "message": args.Message, "channel": args.Channel}, nil
		})

	return server.Run(ctx, &sdk.StdioTransport{})
}

func publicRecordError(err error, missing string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows):
		return errors.New(missing)
	default:
		return errors.New("record operation failed")
	}
}
