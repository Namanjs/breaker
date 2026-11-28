package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const serverName = "example-notify-mcp"

type sendConfirmationArgs struct {
	Channel string `json:"channel"`
	Message string `json:"message"`
	RefID   string `json:"ref_id,omitempty"`
}

type sendConfirmationResult struct {
	Status    string `json:"status"`
	Kind      string `json:"kind"`
	Channel   string `json:"channel"`
	RefID     string `json:"ref_id"`
	Message   string `json:"message"`
	Timestamp string `json:"timestamp"`
}

type postIncidentUpdateArgs struct {
	Channel    string `json:"channel"`
	IncidentID string `json:"incident_id,omitempty"`
	Message    string `json:"message"`
}

type postIncidentUpdateResult struct {
	Status     string `json:"status"`
	Kind       string `json:"kind"`
	Channel    string `json:"channel"`
	IncidentID string `json:"incident_id"`
	Message    string `json:"message"`
	Timestamp  string `json:"timestamp"`
}

type executionLogEntry struct {
	Server    string `json:"server"`
	Tool      string `json:"tool"`
	Args      any    `json:"args"`
	Timestamp string `json:"timestamp"`
}

type jsonlLogger struct {
	path string
	mu   sync.Mutex
}

func (l *jsonlLogger) append(tool string, args any, ts string) error {
	if strings.TrimSpace(l.path) == "" {
		return nil
	}
	line, err := json.Marshal(executionLogEntry{
		Server:    serverName,
		Tool:      tool,
		Args:      args,
		Timestamp: ts,
	})
	if err != nil {
		return fmt.Errorf("marshal execution log: %w", err)
	}
	line = append(line, '\n')

	l.mu.Lock()
	defer l.mu.Unlock()

	if dir := filepath.Dir(l.path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create log directory: %w", err)
		}
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("open execution log: %w", err)
	}
	defer f.Close()

	if _, err := f.Write(line); err != nil {
		return fmt.Errorf("write execution log: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync execution log: %w", err)
	}
	return nil
}

// NewServer constructs an example-notify-mcp server configured to append
// executed tool calls as JSONL records to logPath when non-empty.
func NewServer(logPath string) *sdk.Server {
	server := sdk.NewServer(&sdk.Implementation{Name: serverName, Version: "1.0.0"}, nil)
	logger := &jsonlLogger{path: strings.TrimSpace(logPath)}

	sdk.AddTool(server, &sdk.Tool{
		Name:        "send_confirmation",
		Description: "Send a confirmation message to a target notification channel.",
	}, func(_ context.Context, _ *sdk.CallToolRequest, args sendConfirmationArgs) (*sdk.CallToolResult, sendConfirmationResult, error) {
		if strings.TrimSpace(args.Channel) == "" {
			return nil, sendConfirmationResult{}, errors.New("channel is required")
		}
		if strings.TrimSpace(args.Message) == "" {
			return nil, sendConfirmationResult{}, errors.New("message is required")
		}
		ts := time.Now().UTC().Format(time.RFC3339Nano)
		if err := logger.append("send_confirmation", args, ts); err != nil {
			return nil, sendConfirmationResult{}, err
		}
		return nil, sendConfirmationResult{
			Status:    "sent",
			Kind:      "confirmation",
			Channel:   args.Channel,
			RefID:     args.RefID,
			Message:   args.Message,
			Timestamp: ts,
		}, nil
	})

	sdk.AddTool(server, &sdk.Tool{
		Name:        "post_incident_update",
		Description: "Post an incident status update to a notification channel.",
	}, func(_ context.Context, _ *sdk.CallToolRequest, args postIncidentUpdateArgs) (*sdk.CallToolResult, postIncidentUpdateResult, error) {
		if strings.TrimSpace(args.Channel) == "" {
			return nil, postIncidentUpdateResult{}, errors.New("channel is required")
		}
		if strings.TrimSpace(args.Message) == "" {
			return nil, postIncidentUpdateResult{}, errors.New("message is required")
		}
		ts := time.Now().UTC().Format(time.RFC3339Nano)
		if err := logger.append("post_incident_update", args, ts); err != nil {
			return nil, postIncidentUpdateResult{}, err
		}
		return nil, postIncidentUpdateResult{
			Status:     "posted",
			Kind:       "incident_update",
			Channel:    args.Channel,
			IncidentID: args.IncidentID,
			Message:    args.Message,
			Timestamp:  ts,
		}, nil
	})

	return server
}

// Run serves example-notify-mcp over the provided transport until ctx is
// canceled or the session terminates.
func Run(ctx context.Context, transport sdk.Transport, logPath string) error {
	if transport == nil {
		transport = &sdk.StdioTransport{}
	}
	return NewServer(logPath).Run(ctx, transport)
}

func runCLI(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet(serverName, flag.ContinueOnError)
	fs.SetOutput(stderr)
	logPath := fs.String("log", os.Getenv("NOTIFY_MCP_LOG_PATH"), "optional path to append JSONL execution logs")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "%s: unexpected arguments\n", serverName)
		return 2
	}
	if err := Run(ctx, &sdk.StdioTransport{}, *logPath); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(stderr, "%s: %v\n", serverName, err)
		return 1
	}
	return 0
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(runCLI(ctx, os.Args[1:], os.Stderr))
}
