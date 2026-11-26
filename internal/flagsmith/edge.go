package flagsmith

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	sdk "github.com/Flagsmith/flagsmith-go-client/v5"
	"github.com/Flagsmith/flagsmith-go-client/v5/flagengine/environments"
)

const defaultEdgeURL = "https://edge.api.flagsmith.com/api/v1"

var ErrEdgeSyncTimeout = errors.New("Flagsmith Edge did not reach the expected state before timeout")

var flagsmithHTTP = &http.Client{
	Timeout: 10 * time.Second,
	// Both APIs use credentials in headers, including a custom Edge header.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type EdgeClient struct {
	url string
	key string
}

func NewEdgeClient(edgeURL, serverKey string) *EdgeClient {
	if edgeURL == "" {
		edgeURL = defaultEdgeURL
	}
	return &EdgeClient{url: strings.TrimRight(edgeURL, "/"), key: serverKey}
}

func (e *EdgeClient) FetchEnvironmentDocument(ctx context.Context) ([]byte, *EnvironmentDocument, error) {
	raw, err := requestJSON(ctx, http.MethodGet, e.url+"/environment-document/", sdk.EnvironmentKeyHeader, e.key, nil)
	if err != nil {
		return nil, nil, err
	}
	doc, err := parseEnvironmentDocument(raw)
	return raw, doc, err
}

func (e *EdgeClient) EvaluateIdentity(ctx context.Context, identifier string, traits map[string]any) (*EvalResult, error) {
	body := sdk.IdentityTraits{Identifier: identifier, Transient: true, Traits: transientTraits(traits)}
	raw, err := requestJSON(ctx, http.MethodPost, e.url+"/identities/", sdk.EnvironmentKeyHeader, e.key, body)
	if err != nil {
		return nil, err
	}
	var response struct {
		Flags []struct {
			Feature Feature `json:"feature"`
			Enabled bool    `json:"enabled"`
			Value   any     `json:"feature_state_value"`
		} `json:"flags"`
		MatchedSegments []string `json:"matched_segments"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, fmt.Errorf("decode Flagsmith identity evaluation: %w", err)
	}
	if response.Flags == nil {
		return nil, errors.New("Flagsmith identity evaluation is missing flags")
	}
	result := &EvalResult{Flags: make(map[string]FlagEval, len(response.Flags)), MatchedSegments: response.MatchedSegments}
	for _, flag := range response.Flags {
		result.Flags[flag.Feature.Name] = flagEval(flag.Enabled, flag.Value)
	}
	return result, nil
}

func transientTraits(traits map[string]any) []*sdk.Trait {
	keys := make([]string, 0, len(traits))
	for key := range traits {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]*sdk.Trait, 0, len(keys))
	for _, key := range keys {
		result = append(result, &sdk.Trait{TraitKey: key, TraitValue: traits[key], Transient: true})
	}
	return result
}

func (e *EdgeClient) WaitForEdgeSync(ctx context.Context, previousUpdatedAt string, timeout time.Duration) ([]byte, *EnvironmentDocument, error) {
	return e.waitForDocument(ctx, timeout, func(doc *EnvironmentDocument) bool {
		return doc.UpdatedAt != "" && doc.UpdatedAt != previousUpdatedAt
	})
}

func (e *EdgeClient) waitForDocument(ctx context.Context, timeout time.Duration, ready func(*EnvironmentDocument) bool) ([]byte, *EnvironmentDocument, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	pollCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()

	var latestRaw []byte
	var latestDoc *EnvironmentDocument
	var lastErr error
	for {
		raw, doc, err := e.FetchEnvironmentDocument(pollCtx)
		if err == nil {
			latestRaw, latestDoc = raw, doc
			lastErr = nil
			if ready(doc) {
				return raw, doc, nil
			}
		} else {
			lastErr = err
		}
		select {
		case <-pollCtx.Done():
			if ctx.Err() != nil {
				return latestRaw, latestDoc, ctx.Err()
			}
			return latestRaw, latestDoc, errors.Join(ErrEdgeSyncTimeout, lastErr)
		case <-ticker.C:
		}
	}
}

type memoryOfflineHandler struct {
	env *environments.EnvironmentModel
}

func (h memoryOfflineHandler) GetEnvironment() *environments.EnvironmentModel { return h.env }

func NewOfflineClient(rawEnvDoc []byte) (*sdk.Client, error) {
	// The SDK model needs RFC3339 timestamps. Edge documents can use an ISO
	// string without a timezone, and evaluation never uses this timestamp.
	var document struct {
		environments.EnvironmentModel
		UpdatedAt json.RawMessage `json:"updated_at"`
	}
	if err := json.Unmarshal(rawEnvDoc, &document); err != nil {
		return nil, fmt.Errorf("decode offline environment model: %w", err)
	}
	env := &document.EnvironmentModel
	if env.APIKey == "" || env.Project == nil {
		return nil, errors.New("offline environment document is missing its API key or project")
	}
	if err := validateOfflineStates(env); err != nil {
		return nil, err
	}
	return sdk.NewClient(env.APIKey, sdk.WithOfflineMode(), sdk.WithOfflineHandler(memoryOfflineHandler{env: env})), nil
}

type responseError struct {
	Method string
	Status int
	Detail string
}

func (e *responseError) Error() string {
	message := fmt.Sprintf("Flagsmith %s returned HTTP %d %s", e.Method, e.Status, http.StatusText(e.Status))
	if e.Detail != "" {
		message += ": " + e.Detail
	}
	return message
}

var responseURL = regexp.MustCompile(`https?://[^\s"'<>]+`)

func responseDetail(res *http.Response, req *http.Request, token string) string {
	const limit = 512
	raw, _ := io.ReadAll(io.LimitReader(res.Body, limit))
	detail := string(raw)
	secrets := []string{token, strings.TrimPrefix(token, "Api-Key "), req.URL.RequestURI(), req.URL.Path}
	if _, path, ok := strings.Cut(req.URL.Path, "/environments/"); ok {
		envKey, _, _ := strings.Cut(path, "/")
		secrets = append(secrets, envKey, url.PathEscape(envKey))
	}
	for _, secret := range secrets {
		if secret == "" || secret == "/" {
			continue
		}
		detail = strings.ReplaceAll(detail, secret, "[redacted]")
	}
	if len(raw) == limit {
		// The read limit can cut through a credential echoed at the end.
		longest := 0
		for _, secret := range secrets {
			for n := min(len(secret)-1, len(detail)); n > longest; n-- {
				if strings.HasSuffix(detail, secret[:n]) {
					longest = n
					break
				}
			}
		}
		if longest > 0 {
			detail = detail[:len(detail)-longest] + "[redacted]"
		}
	}
	return strings.TrimSpace(responseURL.ReplaceAllString(detail, "[redacted]"))
}

func requestJSON(ctx context.Context, method, endpoint, header, token string, body any) ([]byte, error) {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode Flagsmith request: %w", err)
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, errors.New("invalid Flagsmith request URL")
	}
	req.Header.Set(header, token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := flagsmithHTTP.Do(req)
	if err != nil {
		// url.Error can include an environment key from a management path.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, fmt.Errorf("Flagsmith %s request: %w", method, err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, &responseError{Method: method, Status: res.StatusCode, Detail: responseDetail(res, req, token)}
	}
	return io.ReadAll(res.Body)
}
