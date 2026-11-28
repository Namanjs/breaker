package config

import (
	"os"
	"reflect"
	"testing"
)

func clearConfigEnv(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	for _, name := range []string{
		"DATABASE_URL", "PORT", "FLAGSMITH_SERVER_KEY", "FLAGSMITH_ORG_API_KEY",
		"FLAGSMITH_EDGE_URL", "FLAGSMITH_API_URL", "UPSTREAM_CMD", "UPSTREAMS",
		"BREAKER_CLIENT_TOKENS", "BREAKER_OPERATOR_TOKENS", "BREAKER_DEMO_CLIENT_TOKEN",
		"BREAKER_PROTECTED_TOOLS", "CORS_ORIGINS", "GEMINI_API_KEY",
		"LLM_BASE_URL", "LLM_API_KEY", "LLM_MODEL",
		"COPILOT_LLM_BASE_URL", "COPILOT_LLM_API_KEY", "COPILOT_LLM_MODEL",
		"SUPPORT_LLM_BASE_URL", "SUPPORT_LLM_API_KEY", "SUPPORT_LLM_MODEL",
	} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLoadDefaults(t *testing.T) {
	clearConfigEnv(t)
	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}

	want := Config{
		DatabaseURL:       "postgres://breaker:breaker@localhost:5439/breaker?sslmode=disable",
		Port:              3001,
		FlagsmithEdgeURL:  "https://edge.api.flagsmith.com/api/v1",
		FlagsmithAPIURL:   "https://api.flagsmith.com/api/v1",
		LLMBaseURL:        "https://generativelanguage.googleapis.com/v1beta/openai",
		LLMModel:          "gemini-3.5-flash-lite",
		CopilotLLMBaseURL: "https://generativelanguage.googleapis.com/v1beta/openai",
		CopilotLLMModel:   "gemini-3.5-flash-lite",
		SupportLLMBaseURL: "https://generativelanguage.googleapis.com/v1beta/openai",
		SupportLLMModel:   "gemini-3.5-flash-lite",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Load() = %+v, want %+v", got, want)
	}
	if got.RequireFlagsmithServerKey() == nil || got.RequireFlagsmithOrgKey() == nil || got.RequireLLMKey() == nil {
		t.Fatal("expected validation to require missing API keys")
	}
}

func TestLoadOverrides(t *testing.T) {
	clearConfigEnv(t)
	dotenv := `PORT=4000
FLAGSMITH_SERVER_KEY=ser.example
FLAGSMITH_ORG_API_KEY=org-example
GEMINI_API_KEY=gemini-example
`
	if err := os.WriteFile(".env", []byte(dotenv), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PORT", "8080")
	t.Setenv("DATABASE_URL", "postgres://example/test")
	t.Setenv("FLAGSMITH_EDGE_URL", "https://edge.example/api/v1")
	t.Setenv("FLAGSMITH_API_URL", "https://management.example/api/v1")
	t.Setenv("UPSTREAM_CMD", "breaker store-mcp")
	t.Setenv("LLM_BASE_URL", "https://llm.example/v1")
	t.Setenv("LLM_MODEL", "default-model")
	t.Setenv("COPILOT_LLM_API_KEY", "copilot-example")
	t.Setenv("SUPPORT_LLM_BASE_URL", "https://support.example/v1")
	t.Setenv("SUPPORT_LLM_MODEL", "support-model")

	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		DatabaseURL:        "postgres://example/test",
		Port:               8080,
		FlagsmithServerKey: "ser.example",
		FlagsmithOrgAPIKey: "org-example",
		FlagsmithEdgeURL:   "https://edge.example/api/v1",
		FlagsmithAPIURL:    "https://management.example/api/v1",
		UpstreamCmd:        "breaker store-mcp",
		LLMBaseURL:         "https://llm.example/v1",
		LLMAPIKey:          "gemini-example",
		LLMModel:           "default-model",
		CopilotLLMBaseURL:  "https://llm.example/v1",
		CopilotLLMAPIKey:   "copilot-example",
		CopilotLLMModel:    "default-model",
		SupportLLMBaseURL:  "https://support.example/v1",
		SupportLLMAPIKey:   "gemini-example",
		SupportLLMModel:    "support-model",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Load() = %+v, want %+v", got, want)
	}
	for _, validate := range []func() error{got.RequireFlagsmithServerKey, got.RequireFlagsmithOrgKey, got.RequireLLMKey} {
		if err := validate(); err != nil {
			t.Error(err)
		}
	}
}

func TestRequireLLMKeyPerRoute(t *testing.T) {
	cfg := Config{CopilotLLMAPIKey: "copilot-example"}
	if cfg.RequireLLMKey() == nil {
		t.Fatal("expected an error for the missing support key")
	}
	cfg.SupportLLMAPIKey = "support-example"
	if err := cfg.RequireLLMKey(); err != nil {
		t.Fatal(err)
	}
}

func TestLoadRejectsInvalidPort(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("PORT", "65536")
	if _, err := Load(); err == nil {
		t.Fatal("Load() accepted an invalid port")
	}
}

func TestLoadUpstreams(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("UPSTREAMS", `[{"name":"infra","command":"breaker-infra --env \"prod staging\""},{"name":"notify","command":"breaker-notify"}]`)
	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := []UpstreamSpec{
		{Name: "infra", Command: `breaker-infra --env "prod staging"`},
		{Name: "notify", Command: "breaker-notify"},
	}
	if !reflect.DeepEqual(got.Upstreams, want) {
		t.Fatalf("Upstreams = %+v, want %+v", got.Upstreams, want)
	}
}

func TestLoadRejectsInvalidUpstreams(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"invalid json", `{not json}`},
		{"empty name", `[{"name":" ","command":"echo ok"}]`},
		{"duplicate name", `[{"name":"infra","command":"echo a"},{"name":"infra","command":"echo b"}]`},
		{"empty command", `[{"name":"infra","command":"  "}]`},
		{"unclosed quote", `[{"name":"infra","command":"echo \"unclosed"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv("UPSTREAMS", tc.raw)
			if _, err := Load(); err == nil {
				t.Fatalf("Load() accepted invalid UPSTREAMS (%s)", tc.name)
			}
		})
	}
}

func TestLoadClientTokens(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("BREAKER_CLIENT_TOKENS", `[{"token":"tok-1","agent_id":"sre-bot","allowed_envs":["staging","dev"],"account_tier":"standard","trusted_traits":{"team":"platform"}}]`)
	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := []ClientCredential{{
		Token:         "tok-1",
		AgentID:       "sre-bot",
		AllowedEnvs:   []string{"staging", "dev"},
		AccountTier:   "standard",
		TrustedTraits: map[string]any{"team": "platform"},
	}}
	if !reflect.DeepEqual(got.ClientTokens, want) {
		t.Fatalf("ClientTokens = %+v, want %+v", got.ClientTokens, want)
	}
}

func TestLoadRejectsInvalidClientTokens(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"invalid json", `[`},
		{"empty token", `[{"token":" ","agent_id":"bot"}]`},
		{"duplicate token", `[{"token":"same","agent_id":"a"},{"token":"same","agent_id":"b"}]`},
		{"empty agent_id", `[{"token":"tok","agent_id":" "}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv("BREAKER_CLIENT_TOKENS", tc.raw)
			if _, err := Load(); err == nil {
				t.Fatalf("Load() accepted invalid BREAKER_CLIENT_TOKENS (%s)", tc.name)
			}
		})
	}
}

func TestLoadOperatorTokensAndWave2Fields(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("BREAKER_OPERATOR_TOKENS", `[{"token":" op-tok-1 ","operator_id":" alice@ops ","role":"author"},{"token":"op-tok-2","operator_id":"bob@ops","role":" Approver "}]`)
	t.Setenv("BREAKER_DEMO_CLIENT_TOKEN", "  demo-tok-123  ")
	t.Setenv("BREAKER_PROTECTED_TOOLS", " transfer_funds, , modify_infra , transfer_funds ")
	t.Setenv("CORS_ORIGINS", " http://localhost:5173 , http://127.0.0.1:5173, , http://localhost:5173 ")

	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	wantOps := []OperatorCredential{
		{Token: "op-tok-1", OperatorID: "alice@ops", Role: OperatorRoleAuthor},
		{Token: "op-tok-2", OperatorID: "bob@ops", Role: OperatorRoleApprover},
	}
	if !reflect.DeepEqual(got.OperatorTokens, wantOps) {
		t.Fatalf("OperatorTokens = %+v, want %+v", got.OperatorTokens, wantOps)
	}
	if got.DemoClientToken != "demo-tok-123" {
		t.Fatalf("DemoClientToken = %q, want %q", got.DemoClientToken, "demo-tok-123")
	}
	wantTools := []string{"transfer_funds", "modify_infra"}
	if !reflect.DeepEqual(got.ProtectedTools, wantTools) {
		t.Fatalf("ProtectedTools = %+v, want %+v", got.ProtectedTools, wantTools)
	}
	wantOrigins := []string{"http://localhost:5173", "http://127.0.0.1:5173"}
	if !reflect.DeepEqual(got.CORSOrigins, wantOrigins) {
		t.Fatalf("CORSOrigins = %+v, want %+v", got.CORSOrigins, wantOrigins)
	}

	clearConfigEnv(t)
	t.Setenv("BREAKER_PROTECTED_TOOLS", " , , ")
	t.Setenv("CORS_ORIGINS", " , ")
	emptyLists, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if emptyLists.ProtectedTools != nil || emptyLists.CORSOrigins != nil {
		t.Fatalf("expected nil for empty comma lists, got ProtectedTools=%v CORSOrigins=%v", emptyLists.ProtectedTools, emptyLists.CORSOrigins)
	}
}

func TestLoadRejectsInvalidOperatorTokens(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"invalid json", `[`},
		{"trailing json", `[{"token":"tok","operator_id":"alice@ops","role":"author"}] {}`},
		{"trailing garbage", `[{"token":"tok","operator_id":"alice@ops","role":"author"}]oops`},
		{"unknown field", `[{"token":"tok","operator_id":"alice@ops","roles":"author"}]`},
		{"empty token", `[{"token":" ","operator_id":"alice@ops","role":"author"}]`},
		{"duplicate token", `[{"token":"same","operator_id":"a","role":"author"},{"token":"same","operator_id":"b","role":"approver"}]`},
		{"empty operator_id", `[{"token":"tok","operator_id":" ","role":"author"}]`},
		{"missing role", `[{"token":"tok","operator_id":"alice@ops"}]`},
		{"unknown role", `[{"token":"tok","operator_id":"alice@ops","role":"admin"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv("BREAKER_OPERATOR_TOKENS", tc.raw)
			if _, err := Load(); err == nil {
				t.Fatalf("Load() accepted invalid BREAKER_OPERATOR_TOKENS (%s)", tc.name)
			}
		})
	}
}

func TestLoadUpstreamEnvValidation(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("UPSTREAMS", `[{"name":"infra","command":"./infra","env":{"API_KEY":"k1"}}]`)
	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Upstreams) != 1 || got.Upstreams[0].Env["API_KEY"] != "k1" {
		t.Fatalf("unexpected upstreams: %+v", got.Upstreams)
	}

	for _, raw := range []string{
		`[{"name":"infra","command":"./infra","env":{"":"v"}}]`,
		`[{"name":"infra","command":"./infra","env":{"BAD=KEY":"v"}}]`,
	} {
		clearConfigEnv(t)
		t.Setenv("UPSTREAMS", raw)
		if _, err := Load(); err == nil {
			t.Fatalf("Load() accepted invalid upstream env %s", raw)
		}
	}
}
