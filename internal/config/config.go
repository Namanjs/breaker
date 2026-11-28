package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/joho/godotenv"
	"github.com/kballard/go-shellquote"
)

const defaultDatabaseURL = "postgres://breaker:breaker@localhost:5439/breaker?sslmode=disable"

// DatabaseURLFromEnv returns DATABASE_URL without loading .env, for isolated child processes.
func DatabaseURLFromEnv() string {
	return envOr("DATABASE_URL", defaultDatabaseURL)
}

// UpstreamSpec configures a named stdio MCP upstream server.
type UpstreamSpec struct {
	Name    string            `json:"name"`
	Command string            `json:"command"`
	Env     map[string]string `json:"env,omitempty"`
}

// ClientCredential configures a verified bearer token and its server-bound identity/traits.
type ClientCredential struct {
	Token         string         `json:"token"`
	AgentID       string         `json:"agent_id"`
	AllowedEnvs   []string       `json:"allowed_envs,omitempty"`
	AccountTier   string         `json:"account_tier,omitempty"`
	TrustedTraits map[string]any `json:"trusted_traits,omitempty"`
}

const (
	OperatorRoleAuthor   = "author"
	OperatorRoleApprover = "approver"
)

// ValidOperatorRole reports whether role is a supported operator role.
func ValidOperatorRole(role string) bool {
	return role == OperatorRoleAuthor || role == OperatorRoleApprover
}

// OperatorCredential configures a verified operator bearer token, its identity, and its role.
type OperatorCredential struct {
	Token      string `json:"token"`
	OperatorID string `json:"operator_id"`
	Role       string `json:"role"`
}

type Config struct {
	DatabaseURL        string
	Port               int
	FlagsmithServerKey string
	FlagsmithOrgAPIKey string
	FlagsmithEdgeURL   string
	FlagsmithAPIURL    string
	UpstreamCmd        string
	Upstreams          []UpstreamSpec
	ClientTokens       []ClientCredential
	OperatorTokens     []OperatorCredential
	DemoClientToken    string
	ProtectedTools     []string
	CORSOrigins        []string

	LLMBaseURL        string
	LLMAPIKey         string
	LLMModel          string
	CopilotLLMBaseURL string
	CopilotLLMAPIKey  string
	CopilotLLMModel   string
	SupportLLMBaseURL string
	SupportLLMAPIKey  string
	SupportLLMModel   string
}

func Load() (Config, error) {
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Config{}, fmt.Errorf("load .env: %w", err)
	}

	port, err := strconv.Atoi(envOr("PORT", "3001"))
	if err != nil || port < 1 || port > 65535 {
		return Config{}, errors.New("PORT must be an integer from 1 to 65535")
	}

	upstreams, err := parseUpstreams(os.Getenv("UPSTREAMS"))
	if err != nil {
		return Config{}, err
	}
	clientTokens, err := parseClientTokens(os.Getenv("BREAKER_CLIENT_TOKENS"))
	if err != nil {
		return Config{}, err
	}
	operatorTokens, err := parseOperatorTokens(os.Getenv("BREAKER_OPERATOR_TOKENS"))
	if err != nil {
		return Config{}, err
	}

	cfg := Config{
		DatabaseURL:        envOr("DATABASE_URL", "postgres://breaker:breaker@localhost:5439/breaker?sslmode=disable"),
		Port:               port,
		FlagsmithServerKey: strings.TrimSpace(os.Getenv("FLAGSMITH_SERVER_KEY")),
		FlagsmithOrgAPIKey: strings.TrimSpace(os.Getenv("FLAGSMITH_ORG_API_KEY")),
		FlagsmithEdgeURL:   envOr("FLAGSMITH_EDGE_URL", "https://edge.api.flagsmith.com/api/v1"),
		FlagsmithAPIURL:    envOr("FLAGSMITH_API_URL", "https://api.flagsmith.com/api/v1"),
		UpstreamCmd:        os.Getenv("UPSTREAM_CMD"),
		Upstreams:          upstreams,
		ClientTokens:       clientTokens,
		OperatorTokens:     operatorTokens,
		DemoClientToken:    strings.TrimSpace(os.Getenv("BREAKER_DEMO_CLIENT_TOKEN")),
		ProtectedTools:     parseCommaList(os.Getenv("BREAKER_PROTECTED_TOOLS")),
		CORSOrigins:        parseCommaList(os.Getenv("CORS_ORIGINS")),
		LLMBaseURL:         envOr("LLM_BASE_URL", "https://generativelanguage.googleapis.com/v1beta/openai"),
		LLMAPIKey:          envOr("LLM_API_KEY", strings.TrimSpace(os.Getenv("GEMINI_API_KEY"))),
		LLMModel:           envOr("LLM_MODEL", "gemini-3.5-flash-lite"),
	}
	cfg.CopilotLLMBaseURL = envOr("COPILOT_LLM_BASE_URL", cfg.LLMBaseURL)
	cfg.CopilotLLMAPIKey = envOr("COPILOT_LLM_API_KEY", cfg.LLMAPIKey)
	cfg.CopilotLLMModel = envOr("COPILOT_LLM_MODEL", cfg.LLMModel)
	cfg.SupportLLMBaseURL = envOr("SUPPORT_LLM_BASE_URL", cfg.LLMBaseURL)
	cfg.SupportLLMAPIKey = envOr("SUPPORT_LLM_API_KEY", cfg.LLMAPIKey)
	cfg.SupportLLMModel = envOr("SUPPORT_LLM_MODEL", cfg.LLMModel)
	return cfg, nil
}

func parseUpstreams(raw string) ([]UpstreamSpec, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	var specs []UpstreamSpec
	if err := json.Unmarshal([]byte(trimmed), &specs); err != nil {
		return nil, fmt.Errorf("parse UPSTREAMS: %w", err)
	}
	if len(specs) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(specs))
	for i, spec := range specs {
		spec.Name = strings.TrimSpace(spec.Name)
		if spec.Name == "" {
			return nil, fmt.Errorf("UPSTREAMS[%d]: name is required", i)
		}
		if _, exists := seen[spec.Name]; exists {
			return nil, fmt.Errorf("UPSTREAMS[%d]: duplicate upstream name %q", i, spec.Name)
		}
		seen[spec.Name] = struct{}{}

		spec.Command = strings.TrimSpace(spec.Command)
		parts, err := shellquote.Split(spec.Command)
		if err != nil || len(parts) == 0 || parts[0] == "" {
			return nil, fmt.Errorf("UPSTREAMS[%d] (%s): command must be an executable followed by optional quoted arguments", i, spec.Name)
		}
		if len(spec.Env) > 0 {
			cleaned := make(map[string]string, len(spec.Env))
			for k, v := range spec.Env {
				key := strings.TrimSpace(k)
				if key == "" || strings.Contains(key, "=") {
					return nil, fmt.Errorf("UPSTREAMS[%d] (%s): invalid env key %q", i, spec.Name, k)
				}
				cleaned[key] = v
			}
			spec.Env = cleaned
		}
		specs[i] = spec
	}
	return specs, nil
}

func parseClientTokens(raw string) ([]ClientCredential, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	var creds []ClientCredential
	if err := json.Unmarshal([]byte(trimmed), &creds); err != nil {
		return nil, fmt.Errorf("parse BREAKER_CLIENT_TOKENS: %w", err)
	}
	if len(creds) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(creds))
	for i, cred := range creds {
		cred.Token = strings.TrimSpace(cred.Token)
		if cred.Token == "" {
			return nil, fmt.Errorf("BREAKER_CLIENT_TOKENS[%d]: token is required", i)
		}
		if _, exists := seen[cred.Token]; exists {
			return nil, fmt.Errorf("BREAKER_CLIENT_TOKENS[%d]: duplicate token", i)
		}
		seen[cred.Token] = struct{}{}

		cred.AgentID = strings.TrimSpace(cred.AgentID)
		if cred.AgentID == "" {
			return nil, fmt.Errorf("BREAKER_CLIENT_TOKENS[%d]: agent_id is required", i)
		}
		cred.AccountTier = strings.TrimSpace(cred.AccountTier)
		creds[i] = cred
	}
	return creds, nil
}

func parseOperatorTokens(raw string) ([]OperatorCredential, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	var creds []OperatorCredential
	decoder := json.NewDecoder(strings.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&creds); err != nil {
		return nil, fmt.Errorf("parse BREAKER_OPERATOR_TOKENS: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("parse BREAKER_OPERATOR_TOKENS: unexpected trailing data")
	}
	if len(creds) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(creds))
	for i, cred := range creds {
		cred.Token = strings.TrimSpace(cred.Token)
		if cred.Token == "" {
			return nil, fmt.Errorf("BREAKER_OPERATOR_TOKENS[%d]: token is required", i)
		}
		if _, exists := seen[cred.Token]; exists {
			return nil, fmt.Errorf("BREAKER_OPERATOR_TOKENS[%d]: duplicate token", i)
		}
		seen[cred.Token] = struct{}{}

		cred.OperatorID = strings.TrimSpace(cred.OperatorID)
		if cred.OperatorID == "" {
			return nil, fmt.Errorf("BREAKER_OPERATOR_TOKENS[%d]: operator_id is required", i)
		}
		cred.Role = strings.ToLower(strings.TrimSpace(cred.Role))
		if !ValidOperatorRole(cred.Role) {
			return nil, fmt.Errorf("BREAKER_OPERATOR_TOKENS[%d]: role must be %q or %q", i, OperatorRoleAuthor, OperatorRoleApprover)
		}
		creds[i] = cred
	}
	return creds, nil
}

func parseCommaList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		item := strings.TrimSpace(part)
		if item == "" {
			continue
		}
		if _, exists := seen[item]; exists {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (c Config) RequireFlagsmithServerKey() error {
	if strings.TrimSpace(c.FlagsmithServerKey) == "" {
		return errors.New("FLAGSMITH_SERVER_KEY is required")
	}
	return nil
}

func (c Config) RequireFlagsmithOrgKey() error {
	if strings.TrimSpace(c.FlagsmithOrgAPIKey) == "" {
		return errors.New("FLAGSMITH_ORG_API_KEY is required")
	}
	return nil
}

// RequireLLMKey checks the effective key for both routes.
func (c Config) RequireLLMKey() error {
	if envKeyMissing(c.CopilotLLMAPIKey, c.LLMAPIKey) || envKeyMissing(c.SupportLLMAPIKey, c.LLMAPIKey) {
		return errors.New("set GEMINI_API_KEY, LLM_API_KEY, or a key for each LLM route")
	}
	return nil
}

func envKeyMissing(routeKey, sharedKey string) bool {
	return strings.TrimSpace(routeKey) == "" && strings.TrimSpace(sharedKey) == ""
}

func envOr(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}
