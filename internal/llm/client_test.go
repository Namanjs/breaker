package llm

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestChatCompletion(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/chat/completions" || r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Error("unexpected completion request")
		}
		var body ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "fixture-model" ||
			len(body.Tools) != 1 || body.Tools[0].Function.Name != "lookup_order" ||
			len(body.Messages) != 2 || body.Messages[1].ToolCallID != "call-0" {
			t.Error("request did not carry model, tool, and tool response")
		}
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call-1","type":"function","function":{"name":"lookup_order","arguments":"{\"id\":1}"}}]}}]}`)
	}))
	defer mock.Close()
	client := NewClient(mock.URL+"/", "fixture-token", "fixture-model", 0)
	got, err := client.Chat(t.Context(), ChatRequest{
		Messages: []Message{{Role: "system", Content: "Look up orders."}, {Role: "tool", Content: "{}", ToolCallID: "call-0"}},
		Tools: []Tool{{Type: "function", Function: FunctionDefinition{Name: "lookup_order",
			Description: "Look up an order", Parameters: json.RawMessage(`{"type":"object"}`)}}},
	})
	if err != nil || got.Role != "assistant" || len(got.ToolCalls) != 1 ||
		got.ToolCalls[0].ID != "call-1" || got.ToolCalls[0].Function.Arguments != `{"id":1}` {
		t.Fatalf("unexpected tool calls: %+v, %v", got, err)
	}
}

func TestChatPreservesToolCallExtraContent(t *testing.T) {
	const signature = `{"google":{"thought_signature":"fixture-signature"}}`
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "gemini-3.5-flash-lite" {
			t.Error("expected the default Gemini model")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(body.Messages) == 1 {
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call-1","type":"function","function":{"name":"lookup_order","arguments":"{}"},"extra_content":%s}]}}]}`, signature)
			return
		}
		if len(body.Messages) != 3 || len(body.Messages[1].ToolCalls) != 1 ||
			string(body.Messages[1].ToolCalls[0].ExtraContent) != signature || body.Messages[2].ToolCallID != "call-1" {
			t.Error("the follow-up did not preserve the original tool call metadata")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ready"}}]}`)
	}))
	defer mock.Close()

	client := NewClient(mock.URL, "fixture-token", "", 0)
	messages := []Message{{Role: "user", Content: "Check my order."}}
	answer, err := client.Chat(t.Context(), ChatRequest{Messages: messages})
	if err != nil {
		t.Fatal(err)
	}
	messages = append(messages, answer, Message{Role: "tool", Content: "{}", ToolCallID: "call-1"})
	reply, err := client.Chat(t.Context(), ChatRequest{Messages: messages})
	if err != nil || reply.Content != "ready" {
		t.Fatalf("unexpected tool follow-up: %+v, %v", reply, err)
	}
}

func TestJSONSchemaFallback(t *testing.T) {
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprintf("provider_rejects_schema=%t", reject), func(t *testing.T) {
			var count atomic.Int32
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := count.Add(1)
				var input ChatRequest
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.ResponseFormat == nil {
					t.Error("missing response format")
					w.WriteHeader(500)
					return
				}
				if n == 1 {
					if input.ResponseFormat.Type != "json_schema" || !json.Valid(input.ResponseFormat.JSONSchema) {
						t.Error("first request did not include its JSON schema")
					}
					if reject {
						http.Error(w, "json_schema is unsupported", 400)
						return
					}
				} else if input.ResponseFormat.Type != "json_object" || input.ResponseFormat.JSONSchema != nil {
					t.Error("fallback did not request json_object")
				}
				fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"{}"}}]}`)
			}))
			defer mock.Close()
			client := NewClient(mock.URL, "fixture-token", "", 0)
			format := &ResponseFormat{Type: "json_schema", JSONSchema: json.RawMessage(`{"name":"test","schema":{"type":"object"}}`)}
			got, err := client.Chat(t.Context(), ChatRequest{ResponseFormat: format})
			want := int32(1)
			if reject {
				want = 2
			}
			if err != nil || got.Content != "{}" || count.Load() != want || format.Type != "json_schema" {
				t.Fatalf("unexpected completion: %+v, %v, %d requests", got, err, count.Load())
			}
		})
	}
}

func TestChatRetryAfter(t *testing.T) {
	var count atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch count.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
		case 2:
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(503)
		default:
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ready"}}]}`)
		}
	}))
	defer mock.Close()
	client := NewClient(mock.URL, "fixture-token", "", 0)
	start := time.Now()
	got, err := client.Chat(t.Context(), ChatRequest{})
	if err != nil || got.Content != "ready" || count.Load() != 3 || time.Since(start) < time.Second {
		t.Fatalf("unexpected retry behavior: %+v, %v, %d requests", got, err, count.Load())
	}
}

func TestChatRedactsErrorsAndStopsRetrying(t *testing.T) {
	const testCredential = "fixture-secret"
	var count atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		w.Header().Set("Retry-After", "0")
		http.Error(w, "Authorization: "+r.Header.Get("Authorization"), 503)
	}))
	defer mock.Close()
	client := NewClient(mock.URL, testCredential, "", 0)
	_, err := client.Chat(t.Context(), ChatRequest{})
	if err == nil || strings.Contains(err.Error(), testCredential) || strings.Contains(err.Error(), "Authorization") ||
		!strings.Contains(err.Error(), "503") || count.Load() != 4 {
		t.Fatal("expected a redacted HTTP 503 after three retries")
	}
	_, err = NewClient("", "", "", 0).Chat(t.Context(), ChatRequest{})
	if !errors.Is(err, ErrMissingKey) {
		t.Fatal("expected missing key error")
	}
}

func TestExtractJSON(t *testing.T) {
	for _, input := range []string{
		` {"ok":true} `,
		"<think>first\ndraft</think>\n<think>another</think>\n```json\n{\"ok\":true}\n```",
		"```\n{\"ok\":true}\n```",
	} {
		if got := ExtractJSON(input); got != `{"ok":true}` {
			t.Errorf("ExtractJSON(%q) = %q", input, got)
		}
	}
	if got := ExtractJSON(`{"text":"<think>example</think>"}`); got != `{"text":"<think>example</think>"}` {
		t.Fatal("stripped text inside JSON")
	}
}
