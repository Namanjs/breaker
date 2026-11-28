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

const serverName = "example-infra-mcp"

type purgeCacheArgs struct {
	Cluster string `json:"cluster"`
	Env     string `json:"env"`
	Reason  string `json:"reason,omitempty"`
}

type purgeCacheResult struct {
	Status    string `json:"status"`
	Cluster   string `json:"cluster"`
	Env       string `json:"env"`
	Reason    string `json:"reason"`
	Timestamp string `json:"timestamp"`
}

type readCacheStatusArgs struct {
	Cluster string `json:"cluster"`
	Env     string `json:"env"`
}

type readCacheStatusResult struct {
	Cluster string  `json:"cluster"`
	Env     string  `json:"env"`
	Status  string  `json:"status"`
	HitRate float64 `json:"hit_rate"`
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

// NewServer constructs an example-infra-mcp server configured to append
// executed tool calls as JSONL records to logPath when non-empty.
func NewServer(logPath string) *sdk.Server {
	server := sdk.NewServer(&sdk.Implementation{Name: serverName, Version: "1.0.0"}, nil)
	logger := &jsonlLogger{path: strings.TrimSpace(logPath)}

	sdk.AddTool(server, &sdk.Tool{
		Name:        "purge_cache",
		Description: "Purge cache entries for a cluster and environment.",
	}, func(_ context.Context, _ *sdk.CallToolRequest, args purgeCacheArgs) (*sdk.CallToolResult, purgeCacheResult, error) {
		if strings.TrimSpace(args.Cluster) == "" {
			return nil, purgeCacheResult{}, errors.New("cluster is required")
		}
		if strings.TrimSpace(args.Env) == "" {
			return nil, purgeCacheResult{}, errors.New("env is required")
		}
		ts := time.Now().UTC().Format(time.RFC3339Nano)
		if err := logger.append("purge_cache", args, ts); err != nil {
			return nil, purgeCacheResult{}, err
		}
		return nil, purgeCacheResult{
			Status:    "purged",
			Cluster:   args.Cluster,
			Env:       args.Env,
			Reason:    args.Reason,
			Timestamp: ts,
		}, nil
	})

	sdk.AddTool(server, &sdk.Tool{
		Name:        "read_cache_status",
		Description: "Read current health and hit rate for a cache cluster.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true},
	}, func(_ context.Context, _ *sdk.CallToolRequest, args readCacheStatusArgs) (*sdk.CallToolResult, readCacheStatusResult, error) {
		if strings.TrimSpace(args.Cluster) == "" {
			return nil, readCacheStatusResult{}, errors.New("cluster is required")
		}
		if strings.TrimSpace(args.Env) == "" {
			return nil, readCacheStatusResult{}, errors.New("env is required")
		}
		ts := time.Now().UTC().Format(time.RFC3339Nano)
		if err := logger.append("read_cache_status", args, ts); err != nil {
			return nil, readCacheStatusResult{}, err
		}
		return nil, readCacheStatusResult{
			Cluster: args.Cluster,
			Env:     args.Env,
			Status:  "healthy",
			HitRate: 0.94,
		}, nil
	})

	return server
}

// Run serves example-infra-mcp over the provided transport until ctx is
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
	logPath := fs.String("log", os.Getenv("INFRA_MCP_LOG_PATH"), "optional path to append JSONL execution logs")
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
