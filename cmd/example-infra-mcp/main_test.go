package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestInfraServerToolsAndLog(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	logPath := filepath.Join(t.TempDir(), "nested", "infra.jsonl")
	serverTransport, clientTransport := sdk.NewInMemoryTransports()

	errCh := make(chan error, 1)
	go func() {
		errCh <- Run(ctx, serverTransport, logPath)
	}()

	client := sdk.NewClient(&sdk.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer func() {
		_ = session.Close()
		cancel()
		if runErr := <-errCh; runErr != nil && !errors.Is(runErr, context.Canceled) {
			t.Fatalf("server run: %v", runErr)
		}
	}()

	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(tools.Tools) != 2 {
		t.Fatalf("expected 2 tools, got %d", len(tools.Tools))
	}

	readRes, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name:      "read_cache_status",
		Arguments: map[string]any{"cluster": "redis-primary", "env": "prod"},
	})
	if err != nil {
		t.Fatalf("call read_cache_status: %v", err)
	}
	if readRes.IsError {
		t.Fatalf("unexpected tool error on read_cache_status: %+v", readRes)
	}
	readObj := structuredMap(t, readRes)
	if readObj["cluster"] != "redis-primary" || readObj["env"] != "prod" || readObj["status"] != "healthy" || readObj["hit_rate"] != 0.94 {
		t.Fatalf("unexpected read_cache_status result: %v", readObj)
	}

	purgeRes, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name: "purge_cache",
		Arguments: map[string]any{
			"cluster": "redis-primary",
			"env":     "staging",
			"reason":  "deploy v42",
		},
	})
	if err != nil {
		t.Fatalf("call purge_cache: %v", err)
	}
	if purgeRes.IsError {
		t.Fatalf("unexpected tool error on purge_cache: %+v", purgeRes)
	}
	purgeObj := structuredMap(t, purgeRes)
	if purgeObj["status"] != "purged" || purgeObj["cluster"] != "redis-primary" || purgeObj["env"] != "staging" || purgeObj["reason"] != "deploy v42" {
		t.Fatalf("unexpected purge_cache result: %v", purgeObj)
	}
	if _, err := time.Parse(time.RFC3339Nano, stringField(t, purgeObj, "timestamp")); err != nil {
		t.Fatalf("invalid purge_cache timestamp: %v", err)
	}

	// Input validation errors should surface as tool errors and must not be logged.
	for _, tc := range []struct {
		name string
		tool string
		args map[string]any
	}{
		{name: "purge missing cluster", tool: "purge_cache", args: map[string]any{"cluster": "  ", "env": "prod"}},
		{name: "purge missing env", tool: "purge_cache", args: map[string]any{"cluster": "redis-primary", "env": ""}},
		{name: "read missing cluster", tool: "read_cache_status", args: map[string]any{"cluster": "", "env": "prod"}},
		{name: "read missing env", tool: "read_cache_status", args: map[string]any{"cluster": "redis-primary", "env": "   "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: tc.tool, Arguments: tc.args})
			if err != nil {
				t.Fatalf("call %s: %v", tc.tool, err)
			}
			if !res.IsError {
				t.Fatalf("expected IsError=true for %s", tc.name)
			}
		})
	}

	entries := readLogEntries(t, logPath)
	if len(entries) != 2 {
		t.Fatalf("expected exactly 2 logged entries, got %d: %+v", len(entries), entries)
	}

	if entries[0].Server != "example-infra-mcp" || entries[0].Tool != "read_cache_status" {
		t.Fatalf("unexpected first log entry: %+v", entries[0])
	}
	if entries[0].Args["cluster"] != "redis-primary" || entries[0].Args["env"] != "prod" {
		t.Fatalf("unexpected first log args: %+v", entries[0].Args)
	}
	if _, err := time.Parse(time.RFC3339Nano, entries[0].Timestamp); err != nil {
		t.Fatalf("invalid first log timestamp: %v", err)
	}

	if entries[1].Server != "example-infra-mcp" || entries[1].Tool != "purge_cache" {
		t.Fatalf("unexpected second log entry: %+v", entries[1])
	}
	if entries[1].Args["cluster"] != "redis-primary" || entries[1].Args["env"] != "staging" || entries[1].Args["reason"] != "deploy v42" {
		t.Fatalf("unexpected second log args: %+v", entries[1].Args)
	}
	if entries[1].Timestamp != purgeObj["timestamp"] {
		t.Fatalf("log timestamp %q != response timestamp %v", entries[1].Timestamp, purgeObj["timestamp"])
	}
}

func TestMain(m *testing.M) {
	if os.Getenv("INFRA_MCP_TEST_SUBPROCESS") == "1" {
		os.Exit(runCLI(context.Background(), os.Args[1:], os.Stderr))
	}
	os.Exit(m.Run())
}

func TestInfraStdioSubprocessAndEnvLog(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	logPath := filepath.Join(t.TempDir(), "stdio.jsonl")
	cmd := exec.CommandContext(ctx, os.Args[0])
	cmd.Env = append(os.Environ(),
		"INFRA_MCP_TEST_SUBPROCESS=1",
		"INFRA_MCP_LOG_PATH="+logPath,
	)

	client := sdk.NewClient(&sdk.Implementation{Name: "stdio-test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &sdk.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect subprocess: %v", err)
	}
	defer func() { _ = session.Close() }()

	res, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name:      "purge_cache",
		Arguments: map[string]any{"cluster": "edge-cache", "env": "prod", "reason": "incident-99"},
	})
	if err != nil {
		t.Fatalf("call purge_cache over stdio: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res)
	}

	entries := readLogEntries(t, logPath)
	if len(entries) != 1 || entries[0].Server != "example-infra-mcp" || entries[0].Tool != "purge_cache" {
		t.Fatalf("unexpected stdio log entries: %+v", entries)
	}
}

type decodedLogEntry struct {
	Server    string         `json:"server"`
	Tool      string         `json:"tool"`
	Args      map[string]any `json:"args"`
	Timestamp string         `json:"timestamp"`
}

func readLogEntries(t *testing.T, path string) []decodedLogEntry {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	entries := make([]decodedLogEntry, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry decodedLogEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("unmarshal log line %q: %v", line, err)
		}
		entries = append(entries, entry)
	}
	return entries
}

func structuredMap(t *testing.T, res *sdk.CallToolResult) map[string]any {
	t.Helper()
	obj, ok := res.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("expected map structured content, got %T (%+v)", res.StructuredContent, res)
	}
	return obj
}

func stringField(t *testing.T, obj map[string]any, key string) string {
	t.Helper()
	val, ok := obj[key].(string)
	if !ok {
		t.Fatalf("expected string %q in %v", key, obj)
	}
	return val
}
