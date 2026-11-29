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

func TestNotifyServerToolsAndLog(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	logPath := filepath.Join(t.TempDir(), "nested", "notify.jsonl")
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

	confRes, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name: "send_confirmation",
		Arguments: map[string]any{
			"channel": "#ops-deploys",
			"message": "Cache purge finished",
			"ref_id":  "req-42",
		},
	})
	if err != nil {
		t.Fatalf("call send_confirmation: %v", err)
	}
	if confRes.IsError {
		t.Fatalf("unexpected tool error on send_confirmation: %+v", confRes)
	}
	confObj := structuredMap(t, confRes)
	if confObj["status"] != "sent" || confObj["kind"] != "confirmation" || confObj["channel"] != "#ops-deploys" || confObj["ref_id"] != "req-42" || confObj["message"] != "Cache purge finished" {
		t.Fatalf("unexpected send_confirmation result: %v", confObj)
	}
	if _, err := time.Parse(time.RFC3339Nano, stringField(t, confObj, "timestamp")); err != nil {
		t.Fatalf("invalid send_confirmation timestamp: %v", err)
	}

	incRes, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name: "post_incident_update",
		Arguments: map[string]any{
			"channel":     "#incidents",
			"incident_id": "INC-101",
			"message":     "Mitigation applied",
		},
	})
	if err != nil {
		t.Fatalf("call post_incident_update: %v", err)
	}
	if incRes.IsError {
		t.Fatalf("unexpected tool error on post_incident_update: %+v", incRes)
	}
	incObj := structuredMap(t, incRes)
	if incObj["status"] != "posted" || incObj["kind"] != "incident_update" || incObj["channel"] != "#incidents" || incObj["incident_id"] != "INC-101" || incObj["message"] != "Mitigation applied" {
		t.Fatalf("unexpected post_incident_update result: %v", incObj)
	}
	if _, err := time.Parse(time.RFC3339Nano, stringField(t, incObj, "timestamp")); err != nil {
		t.Fatalf("invalid post_incident_update timestamp: %v", err)
	}

	// Input validation errors should surface as tool errors and must not be logged.
	for _, tc := range []struct {
		name string
		tool string
		args map[string]any
	}{
		{name: "confirmation missing channel", tool: "send_confirmation", args: map[string]any{"channel": " ", "message": "ok"}},
		{name: "confirmation missing message", tool: "send_confirmation", args: map[string]any{"channel": "#ops", "message": ""}},
		{name: "incident missing channel", tool: "post_incident_update", args: map[string]any{"channel": "", "message": "update"}},
		{name: "incident missing message", tool: "post_incident_update", args: map[string]any{"channel": "#incidents", "message": "   "}},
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

	if entries[0].Server != "example-notify-mcp" || entries[0].Tool != "send_confirmation" {
		t.Fatalf("unexpected first log entry: %+v", entries[0])
	}
	if entries[0].Args["channel"] != "#ops-deploys" || entries[0].Args["message"] != "Cache purge finished" || entries[0].Args["ref_id"] != "req-42" {
		t.Fatalf("unexpected first log args: %+v", entries[0].Args)
	}
	if entries[0].Timestamp != confObj["timestamp"] {
		t.Fatalf("log timestamp %q != response timestamp %v", entries[0].Timestamp, confObj["timestamp"])
	}

	if entries[1].Server != "example-notify-mcp" || entries[1].Tool != "post_incident_update" {
		t.Fatalf("unexpected second log entry: %+v", entries[1])
	}
	if entries[1].Args["channel"] != "#incidents" || entries[1].Args["incident_id"] != "INC-101" || entries[1].Args["message"] != "Mitigation applied" {
		t.Fatalf("unexpected second log args: %+v", entries[1].Args)
	}
	if entries[1].Timestamp != incObj["timestamp"] {
		t.Fatalf("log timestamp %q != response timestamp %v", entries[1].Timestamp, incObj["timestamp"])
	}
}

func TestMain(m *testing.M) {
	if os.Getenv("NOTIFY_MCP_TEST_SUBPROCESS") == "1" {
		os.Exit(runCLI(context.Background(), os.Args[1:], os.Stderr))
	}
	os.Exit(m.Run())
}

func TestNotifyStdioSubprocessAndFlagLog(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	logPath := filepath.Join(t.TempDir(), "stdio.jsonl")
	cmd := exec.CommandContext(ctx, os.Args[0], "--log", logPath)
	cmd.Env = append(os.Environ(), "NOTIFY_MCP_TEST_SUBPROCESS=1")

	client := sdk.NewClient(&sdk.Implementation{Name: "stdio-test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &sdk.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect subprocess: %v", err)
	}
	defer func() { _ = session.Close() }()

	res, err := session.CallTool(ctx, &sdk.CallToolParams{
		Name:      "send_confirmation",
		Arguments: map[string]any{"channel": "#ops", "message": "done"},
	})
	if err != nil {
		t.Fatalf("call send_confirmation over stdio: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res)
	}

	entries := readLogEntries(t, logPath)
	if len(entries) != 1 || entries[0].Server != "example-notify-mcp" || entries[0].Tool != "send_confirmation" {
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
