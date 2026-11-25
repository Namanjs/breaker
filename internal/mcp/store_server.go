package mcp

import (
	"context"
	"errors"

	"github.com/Namanjs/breaker/internal/db"
	"github.com/jackc/pgx/v5"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func RunStoreServer(ctx context.Context, store *db.Store) error {
	server := sdk.NewServer(&sdk.Implementation{Name: "breaker-store", Version: "1.0.0"}, nil)

	sdk.AddTool(server, &sdk.Tool{Name: "lookup_order", Description: "Look up an order by ID."},
		func(ctx context.Context, _ *sdk.CallToolRequest, args struct {
			OrderID string `json:"order_id"`
		}) (*sdk.CallToolResult, db.Order, error) {
			order, err := store.GetOrder(ctx, args.OrderID)
			return nil, order, publicOrderError(err, "order not found")
		})
	sdk.AddTool(server, &sdk.Tool{Name: "issue_refund", Description: "Refund some or all of an order's remaining balance."},
		func(ctx context.Context, _ *sdk.CallToolRequest, args struct {
			OrderID string  `json:"order_id"`
			Amount  float64 `json:"amount"`
			Reason  string  `json:"reason,omitempty"`
		}) (*sdk.CallToolResult, db.Order, error) {
			if args.Amount <= 0 {
				return nil, db.Order{}, errors.New("refund amount must be positive")
			}
			order, err := store.ApplyRefund(ctx, args.OrderID, args.Amount)
			return nil, order, publicOrderError(err, "order not found or refund exceeds the remaining balance")
		})
	sdk.AddTool(server, &sdk.Tool{Name: "cancel_order", Description: "Cancel an order by ID."},
		func(ctx context.Context, _ *sdk.CallToolRequest, args struct {
			OrderID string `json:"order_id"`
			Reason  string `json:"reason,omitempty"`
		}) (*sdk.CallToolResult, db.Order, error) {
			order, err := store.CancelOrder(ctx, args.OrderID)
			return nil, order, publicOrderError(err, "order not found")
		})
	sdk.AddTool(server, &sdk.Tool{Name: "send_reply", Description: "Send a reply to a support ticket."},
		func(_ context.Context, _ *sdk.CallToolRequest, args struct {
			TicketID string `json:"ticket_id"`
			Message  string `json:"message"`
		}) (*sdk.CallToolResult, map[string]string, error) {
			return nil, map[string]string{"ticket_id": args.TicketID, "status": "sent", "message": args.Message}, nil
		})

	return server.Run(ctx, &sdk.StdioTransport{})
}

func publicOrderError(err error, missing string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows):
		return errors.New(missing)
	default:
		return errors.New("order operation failed")
	}
}
