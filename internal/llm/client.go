package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const DefaultBaseURL = "https://generativelanguage.googleapis.com/v1beta/openai"

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
	// Gemini requires its thought signature on subsequent messages in the same turn.
	ExtraContent json.RawMessage `json:"extra_content,omitempty"`
}

type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type Tool struct {
	Type     string             `json:"type"`
	Function FunctionDefinition `json:"function"`
}

type FunctionDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type ResponseFormat struct {
	Type       string          `json:"type"`
	JSONSchema json.RawMessage `json:"json_schema,omitempty"`
}

type ChatRequest struct {
	Model          string          `json:"model"`
	Messages       []Message       `json:"messages"`
	Tools          []Tool          `json:"tools,omitempty"`
	ResponseFormat *ResponseFormat `json:"response_format,omitempty"`
}

type Client struct {
	url, key, model string
	http            *http.Client
	minInterval     time.Duration
	mu              sync.Mutex
	next            time.Time
}

// NewClient uses a 1.5-second interval by default. Pass zero to disable pacing.
func NewClient(baseURL, key, model string, interval ...time.Duration) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	if model == "" {
		model = "gemini-3.5-flash-lite"
	}
	minInterval := 1500 * time.Millisecond
	if len(interval) > 0 {
		minInterval = interval[0]
	}
	return &Client{
		url: strings.TrimRight(baseURL, "/") + "/chat/completions", key: strings.TrimSpace(key), model: model,
		minInterval: minInterval,
		http: &http.Client{
			Timeout:       45 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

var ErrMissingKey = errors.New("configure COPILOT_LLM_API_KEY, LLM_API_KEY, or GEMINI_API_KEY")

func (c *Client) Chat(ctx context.Context, request ChatRequest) (Message, error) {
	if c.key == "" {
		return Message{}, ErrMissingKey
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if request.Model == "" {
		request.Model = c.model
	}
	for retries := 0; ; {
		payload, err := json.Marshal(request)
		if err != nil {
			return Message{}, errors.New("encode LLM chat request")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(payload))
		if err != nil {
			return Message{}, errors.New("invalid LLM endpoint URL")
		}
		req.Header.Set("Authorization", "Bearer "+c.key)
		req.Header.Set("Content-Type", "application/json")
		if err := c.pace(ctx); err != nil {
			return Message{}, err
		}
		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return Message{}, ctx.Err()
			}
			return Message{}, errors.New("LLM chat request failed")
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if err != nil {
			if ctx.Err() != nil {
				return Message{}, ctx.Err()
			}
			return Message{}, errors.New("read LLM chat response")
		}
		status := resp.StatusCode
		if status >= 200 && status < 300 {
			var result struct {
				Choices []struct {
					Message Message `json:"message"`
				} `json:"choices"`
			}
			if json.Unmarshal(body, &result) != nil || len(result.Choices) == 0 {
				return Message{}, errors.New("invalid LLM chat response")
			}
			return result.Choices[0].Message, nil
		}

		if request.ResponseFormat != nil && request.ResponseFormat.Type == "json_schema" &&
			(status == 400 || status == 422) {
			request.ResponseFormat = &ResponseFormat{Type: "json_object"}
			continue
		}
		if retries == 3 || !retryable(status) {
			// Provider error bodies and transport errors may reflect credentials.
			return Message{}, fmt.Errorf("LLM chat request failed (HTTP %d)", status)
		}
		delay := retryAfter(resp.Header.Get("Retry-After"), time.Second<<retries)
		retries++
		if err := wait(ctx, delay); err != nil {
			return Message{}, err
		}
	}
}

func retryable(status int) bool {
	return status == 429 || status == 500 || status == 502 || status == 503 || status == 504 || status == 529
}

func retryAfter(header string, fallback time.Duration) time.Duration {
	if seconds, err := strconv.ParseUint(strings.TrimSpace(header), 10, 32); err == nil {
		return time.Duration(seconds) * time.Second
	}
	if until, err := http.ParseTime(header); err == nil {
		return max(0, time.Until(until))
	}
	return fallback
}

func (c *Client) pace(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		c.mu.Lock()
		now := time.Now()
		delay := c.next.Sub(now)
		if delay <= 0 {
			c.next = now.Add(c.minInterval)
			c.mu.Unlock()
			return nil
		}
		c.mu.Unlock()
		if err := wait(ctx, delay); err != nil {
			return err
		}
	}
}

func wait(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

var thinking = regexp.MustCompile(`(?is)^<think\s*>.*?</think\s*>\s*`)

func ExtractJSON(text string) string {
	text = stripThinking(text)
	if strings.HasPrefix(text, "```") && strings.HasSuffix(text, "```") {
		if line, body, ok := strings.Cut(text, "\n"); ok && (strings.TrimSpace(line) == "```" || strings.EqualFold(strings.TrimSpace(line), "```json")) {
			text = strings.TrimSuffix(body, "```")
		}
	}
	return stripThinking(text)
}

func stripThinking(text string) string {
	text = strings.TrimSpace(text)
	for thinking.MatchString(text) {
		text = thinking.ReplaceAllString(text, "")
	}
	return text
}
