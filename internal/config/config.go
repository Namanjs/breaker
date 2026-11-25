package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/joho/godotenv"
)

type Config struct {
	DatabaseURL        string
	Port               int
	FlagsmithServerKey string
	FlagsmithOrgAPIKey string
	FlagsmithEdgeURL   string
	FlagsmithAPIURL    string
	UpstreamCmd        string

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

	cfg := Config{
		DatabaseURL:        envOr("DATABASE_URL", "postgres://breaker:breaker@localhost:5439/breaker?sslmode=disable"),
		Port:               port,
		FlagsmithServerKey: strings.TrimSpace(os.Getenv("FLAGSMITH_SERVER_KEY")),
		FlagsmithOrgAPIKey: strings.TrimSpace(os.Getenv("FLAGSMITH_ORG_API_KEY")),
		FlagsmithEdgeURL:   envOr("FLAGSMITH_EDGE_URL", "https://edge.api.flagsmith.com/api/v1"),
		FlagsmithAPIURL:    envOr("FLAGSMITH_API_URL", "https://api.flagsmith.com/api/v1"),
		UpstreamCmd:        os.Getenv("UPSTREAM_CMD"),
		LLMBaseURL:         envOr("LLM_BASE_URL", "https://generativelanguage.googleapis.com/v1beta/openai"),
		LLMAPIKey:          envOr("LLM_API_KEY", strings.TrimSpace(os.Getenv("GEMINI_API_KEY"))),
		LLMModel:           envOr("LLM_MODEL", "gemini-2.5-flash"),
	}
	cfg.CopilotLLMBaseURL = envOr("COPILOT_LLM_BASE_URL", cfg.LLMBaseURL)
	cfg.CopilotLLMAPIKey = envOr("COPILOT_LLM_API_KEY", cfg.LLMAPIKey)
	cfg.CopilotLLMModel = envOr("COPILOT_LLM_MODEL", cfg.LLMModel)
	cfg.SupportLLMBaseURL = envOr("SUPPORT_LLM_BASE_URL", cfg.LLMBaseURL)
	cfg.SupportLLMAPIKey = envOr("SUPPORT_LLM_API_KEY", cfg.LLMAPIKey)
	cfg.SupportLLMModel = envOr("SUPPORT_LLM_MODEL", envOr("LLM_MODEL", "gemini-2.5-flash-lite"))
	return cfg, nil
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
