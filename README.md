# Breaker

**Circuit breakers for AI agents — MCP guardrail gateway powered by Flagsmith.**

**Live Demo:** https://breaker-rose.vercel.app · **Demo Video:** https://youtu.be/74zCdGHpOf0

[![Go 1.27+](https://img.shields.io/badge/Go-1.27%2B-00ADD8?style=flat-square&logo=go&logoColor=white)](https://go.dev/)
[![Flagsmith Go SDK v5](https://img.shields.io/badge/Flagsmith-Go%20SDK%20v5-6633FF?style=flat-square)](https://www.flagsmith.com/)
[![MCP Streamable HTTP](https://img.shields.io/badge/MCP-Streamable%20HTTP-111111?style=flat-square)](https://modelcontextprotocol.io/)
[![Toggle Wars Track 02](https://img.shields.io/badge/Toggle%20Wars-Track%2002%3A%20AI%20Agents%20%26%20Feature%20Flags-22C55E?style=flat-square)](https://www.flagsmith.com/)

## What Breaker Does

- **Simulate before you flip**: Draft guardrail policies in natural language or the visual builder and replay them offline against historical traces (`POST /api/dry-run`) using Flagsmith Go SDK v5, separating direct blocks from `CANCELLED_BY_DEPENDENCY` and `UNKNOWN_AFTER_BLOCK`.
- **Two-person approval with drift safety**: Freeze baseline Flagsmith, trace, and dry-run fingerprints into an immutable review; enforce separate `author` and `approver` roles and reject stale reviews (`409 REVIEW_DRIFTED`) if state changes before publish.
- **Enforce at admission & kill-switch instantly**: Route `tools/call` across stdio MCP upstreams with bearer-token trust boundaries, instant `tool_*` kill switches (`tools/list_changed` + `BLOCKED_KILL_SWITCH`), and post-deploy verification with 1-click revert.

## Architecture

```mermaid
flowchart LR
    agent["AI Agent / MCP Client"] -->|"POST /mcp (Bearer + X-Env)"| gw["Breaker Gateway (/mcp)"]
    gw <-->|"Live Eval & Poller (2s)"| edge["Flagsmith Edge API"]
    gw -->|"Allowed"| up["Upstream MCP (stdio)"]
    gw -->|"Traces & Reviews"| pg["Postgres 16"]
    api["Operator API (/api/*) & Web UI"] -->|"Dry-Run & Verify"| sdk["Flagsmith Go SDK v5"]
    api -->|"Publish & Revert"| mgmt["Flagsmith Management API"]
    api <-->|"NL Drafts"| llm["Gemini (OpenAI-compat)"]
```

## How Breaker Uses Flagsmith

- **Per-tool policies (`policy_<tool>`)**: `remote_config` JSON with `fallback_message`, `blocked_envs`, `max_amount`, and typed `arg_rules` (`allowed_values` / `blocked_values`).
- **Instant kill switches (`tool_<tool>`)**: Boolean flags synced by a session-scoped `Poller` (2s while active, 0 idle Edge calls) that remove tools via `tools/list_changed` and return `BLOCKED_KILL_SWITCH`.
- **Run-level rate guardrails (`agent_guardrails`)**: `{"max_actions_per_run": <int>}` enforced across non-messaging tools (`send_message` exempt), returning `BLOCKED_RATE_LIMIT`.
- **Segments & overrides**: Evaluates Flagsmith segments (`vip_accounts`, `standard_accounts`, `prod_env`) with `upsert_segment_override` / `remove_segment_override`.
- **Offline replay, publish & revert**: Uses Go SDK v5 (`EvaluateOffline`) for zero-side-effect `POST /api/dry-run` and deterministic SHA-256 `PolicyStateFingerprint`, plus Management API publishing with `ErrBaselineDrifted` checks, `POST /api/deployments/{id}/reconcile`, and `POST /api/policies/{id}/revert`.

## Operator Dashboard (`web/`)

1. **Overview (`/dashboard/overview`)**: Live KPIs, allowed/blocked/rate-limited breakdown chart, recent tool calls, and expandable multi-step run traces.
2. **Draft Policy (`/dashboard/draft`)**: 3-step natural-language (`POST /api/assistant/draft`) or visual rule builder paired with a live `POST /api/dry-run` impact panel.
3. **Policies (`/dashboard/policies`)**: Connected Flagsmith `Policy Rules`, `Tool Kill Switches`, and `Segment Overrides` synced from `/api/flagsmith/state`.
4. **Reviews (`/dashboard/reviews`)**: Two-person approval queue with proposed Flagsmith diffs, audit fingerprints, and `Approve & Publish`.
5. **Deployments (`/dashboard/deployments`)**: Live post-deploy verification (`verified`, `regression_detected`), Before/After diffs, `Reconcile Now`, and 1-click `Revert Policy`.

## Quickstart

Requires **Go 1.27+**, **Docker Compose**, **Node.js & npm**, a **Flagsmith** environment (`FLAGSMITH_SERVER_KEY`, `FLAGSMITH_ORG_API_KEY`), and `GEMINI_API_KEY`.

1. **Start Postgres & configure `.env`**:
   ```sh
   docker compose up -d --wait && cp .env.example .env
   # Set FLAGSMITH_SERVER_KEY, FLAGSMITH_ORG_API_KEY, and GEMINI_API_KEY in .env
   ```
2. **Provision Postgres & Flagsmith baseline** (`--db-only` skips Flagsmith):
   ```sh
   go run ./cmd/breaker setup
   ```
3. **Start the Breaker gateway & API** (`http://127.0.0.1:3001`):
   ```sh
   go run ./cmd/breaker serve
   ```
4. **Start the Operator Dashboard** (`http://127.0.0.1:5173/dashboard`, landing page at `/`):
   ```sh
   cd web && npm install && npm run dev
   ```
5. **Connect any Streamable HTTP MCP client** to `http://127.0.0.1:3001/mcp` (e.g., Claude Code or `.cursor/mcp.json`):
   ```sh
   claude mcp add --transport http breaker http://127.0.0.1:3001/mcp \
     --header 'X-Trait-Account-Tier: standard' --header 'X-Agent-Id: cursor-ops' --header 'X-Env: prod'
   ```

## Testing

```sh
docker compose up -d --wait
go test -race ./...
cd web && npm run build
```

*(Credential-free multi-upstream smoke test: `go test -race -run TestPredictionVsRealityTwoExternalUpstreams ./internal/api`)*

---

<details>
<summary>External Multi-Server Walkthrough (CLI Demo)</summary>

Build `breaker` plus the two JSONL-logging stdio MCP servers (`example-infra-mcp`, `example-notify-mcp`):

```sh
docker compose up -d --wait
demo_db="breaker_external_$(date +%s)_$$"
docker compose exec -T postgres createdb -U breaker "$demo_db"
export DATABASE_URL="postgres://breaker:breaker@127.0.0.1:5439/$demo_db?sslmode=disable"
demo_dir="$(mktemp -d)"

go build -o "$demo_dir/breaker" ./cmd/breaker
go build -o "$demo_dir/infra" ./cmd/example-infra-mcp
go build -o "$demo_dir/notify" ./cmd/example-notify-mcp
export UPSTREAMS="[{\"name\":\"infra\",\"command\":\"$demo_dir/infra --log $demo_dir/infra.jsonl\"},{\"name\":\"notify\",\"command\":\"$demo_dir/notify --log $demo_dir/notify.jsonl\"}]"
"$demo_dir/breaker" setup --external
```

Run in **Two-person approval mode** (`BREAKER_OPERATOR_TOKENS` set):

```sh
export BREAKER_OPERATOR_TOKENS='[{"token":"alice-author-tok","operator_id":"alice@ops","role":"author"},{"token":"alice-approver-tok","operator_id":"alice@ops","role":"approver"},{"token":"bob-approver-tok","operator_id":"bob@ops","role":"approver"}]'
"$demo_dir/breaker" serve &
curl --fail --retry 10 --retry-connrefused --retry-delay 1 http://127.0.0.1:3001/healthz

BREAKER_OPERATOR_TOKEN=alice-author-tok "$demo_dir/breaker" demo propose
BREAKER_OPERATOR_TOKEN=alice-approver-tok "$demo_dir/breaker" demo approve <review-id> <baseline-run-id> "$demo_dir/infra.jsonl" "$demo_dir/notify.jsonl"   # 403 self-approval rejected
BREAKER_OPERATOR_TOKEN=bob-approver-tok "$demo_dir/breaker" demo approve <review-id> <baseline-run-id> "$demo_dir/infra.jsonl" "$demo_dir/notify.jsonl"     # publishes & verifies
BREAKER_OPERATOR_TOKEN=bob-approver-tok "$demo_dir/breaker" demo verify <deployment-id> <baseline-run-id> "$demo_dir/infra.jsonl" "$demo_dir/notify.jsonl"   # optional re-verify
```

Or run in **Open mode** (`unset BREAKER_OPERATOR_TOKENS`): `"$demo_dir/breaker" demo "$demo_dir/infra.jsonl" "$demo_dir/notify.jsonl"`.

</details>

<details>
<summary>API Routes & Environment Variables</summary>

### HTTP Routes (`internal/api/server.go`)

When `BREAKER_OPERATOR_TOKENS` is set, all `/api/*` routes require `Authorization: Bearer <token>`.

| Method & Path | Role | Behavior |
| --- | --- | --- |
| `ANY /mcp` | Client Bearer (if set) | Streamable HTTP MCP gateway (`tools/list`, `tools/call`, `tools/list_changed`). |
| `GET /healthz` | Public | Health check (`{"status":"ok"}`). |
| `GET /api/events` | Any operator | SSE stream (`flagsmith_sync`, `tools_list_changed`, `tool_call`, `run_update`, `batch_status`, `runner_tools_updated`, `policy_applied`, `policy_reverted`). |
| `GET /api/flagsmith/state` | Any operator | Flagsmith `EnvironmentSummary` + connected `tools` catalog. |
| `GET /api/traces` | Any operator | Recent agent runs and tool calls (`?source=`, `?limit=` up to `200`). |
| `GET /api/records` | Any operator | List `ops_records` rows used by built-in `store-mcp`. |
| `GET /api/reviews` / `GET /api/reviews/{id}` | Any operator | List or fetch `policy_reviews`. |
| `POST /api/reviews` | `author` | Validate, simulate `ops`, freeze `reviewed_call_ids`, persist `pending` review. |
| `POST /api/reviews/{id}/approve` | `approver` | Re-verify frozen replay/baseline (`409 REVIEW_DRIFTED`, `403` self-approval), publish to Flagsmith, finalize `'applied'`. |
| `POST /api/dry-run` | Any operator | Simulate `{"ops":[...]}` against live Flagsmith & traces without persisting. |
| `POST /api/assistant/draft` | `author` | Draft `ops` via LLM + `Simulate` + `EvaluateReviewChecks` (persists unless `preview_only: true`). |
| `GET /api/deployments` | Any operator | List `policy_deployments`. |
| `GET /api/deployments/{id}/verify` | Any operator | Re-evaluate up to `2000` post-deploy calls against saved snapshot. |
| `POST /api/deployments/{id}/reconcile` | `approver` | Reconcile interrupted `'publishing'` deployment against live Flagsmith. |
| `POST /api/policies/{id}/revert` | `approver` | Drift-checked rollback of an `'applied'` deployment to `before_snapshot_json`. |
| `GET /api/demo/status` | Any operator | Built-in multi-agent demo batch runner status. |
| `POST /api/demo/run-batch` \| `pause` \| `resume` \| `stop` | `author` | Control the 4-task demo batch runner. |

### Environment Variables (`internal/config/config.go` & `web/`)

| Variable | Default | Description |
| --- | --- | --- |
| `FLAGSMITH_SERVER_KEY` / `FLAGSMITH_ORG_API_KEY` | *(required)* | Flagsmith server key (`ser.*`) and Org API key (for writes/setup). |
| `FLAGSMITH_EDGE_URL` / `FLAGSMITH_API_URL` | Flagsmith Cloud URLs | Edge (`edge.api.flagsmith.com/api/v1`) & Management (`api.flagsmith.com/api/v1`) URLs. |
| `GEMINI_API_KEY` / `LLM_API_KEY` | — | Default LLM key (`LLM_API_KEY` overrides `GEMINI_API_KEY`). |
| `LLM_BASE_URL` / `LLM_MODEL` | Gemini OpenAI-compat / `gemini-3.5-flash-lite` | OpenAI-compatible base URL and model ID. |
| `COPILOT_LLM_*` / `SUPPORT_LLM_*` | Inherits `LLM_*` | `_BASE_URL`, `_API_KEY`, `_MODEL` overrides for Rule Assistant / batch runner. |
| `DATABASE_URL` | `postgres://breaker:breaker@localhost:5439/breaker?sslmode=disable` | Postgres 16 connection string. |
| `HOST` / `PORT` | `127.0.0.1` / `3001` | Bind host and listen port for `breaker serve`. |
| `UPSTREAMS` / `UPSTREAM_CMD` | Built-in `store-mcp` | JSON array of `{"name","command","env"}` upstreams, or single command string. |
| `BREAKER_CLIENT_TOKENS` / `BREAKER_DEMO_CLIENT_TOKEN` | — | JSON array of `/mcp` client bearer tokens, and scoped demo client token. |
| `BREAKER_OPERATOR_TOKENS` / `BREAKER_OPERATOR_TOKEN` | — | JSON array of `/api/*` operator tokens (`author`/`approver`), and CLI token. |
| `BREAKER_PROTECTED_TOOLS` | `read_data,send_message` | Comma-separated critical tools checked alongside `ReadOnlyHint`. |
| `CORS_ORIGINS` / `VITE_API_BASE_URL` | — / `""` (Vite `/api` proxy) | Allowed cross-origin `/api/*` origins and optional standalone frontend backend origin. |

</details>
