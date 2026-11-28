# Breaker

**Simulate policy impact honestly before shipping, approve the exact reviewed state, enforce it across real MCP upstreams, and verify live traffic after publish.**

Breaker is a Streamable HTTP MCP gateway and Flagsmith policy engine that sits between AI agents and upstream MCP tool servers.

## How Breaker works

An ops agent (`infra-bot`) tries to purge a `prod` cache with `purge_cache` or `modify_infra`, or a finance agent (`finance-bot`) attempts a $400 `transfer_funds` call. You want Standard transfers over $50 escalated to a human while VIP accounts stay automated up to $250, and production infrastructure changes blocked outright—even when the model calls the tool anyway.

Before forwarding any `tools/call`, Breaker authenticates the client (when `BREAKER_CLIENT_TOKENS` is set), resolves traits (`account_tier`, `env`, `agent_id`, `amount`), evaluates live Flagsmith flags and segment overrides, and records every call in Postgres alongside the `effective_policy_revision`. Blocked calls never reach the upstream MCP server; Breaker returns a structured policy error to the agent instead.

To make policy changes safe before, during, and after rollout:

1. **Draft & replay honestly**: Draft changes in plain English (with the discovered upstream tool catalog passed to the Rule Assistant) or structured ops, then run an offline **Dry Run** via the Flagsmith Go SDK v5 offline engine. Breaker separates each call's direct `policy_decision` from its `workflow_prediction` so unknown downstream dependencies are never mislabeled as guaranteed cancellations.
2. **Approve the exact reviewed state**: Every preview creates an immutable review record bound to `baseline_env_revision`, `trace_fingerprint`, `report_hash`, and bounded frozen `reviewed_call_ids`. If Flagsmith state drifts before approval or apply, Breaker rejects the stale approval with `409 Conflict` (`REVIEW_DRIFTED`) and issues a fresh replacement review.
3. **Enforce across real MCP upstreams**: Route tools across one or more stdio MCP servers (`UPSTREAMS` or `UPSTREAM_CMD`), push `tools/list_changed` to connected clients when `tool_*` kill switches flip, and deny post-flip calls immediately at admission while letting already-admitted upstream calls finish cleanly.
4. **Verify what went live**: Query `GET /api/deployments/{id}/verify` to attribute post-publish live tool calls by `effective_policy_revision`, and run standalone MCP upstreams (`cmd/example-infra-mcp` and `cmd/example-notify-mcp`) with JSONL execution logs to prove blocked calls never executed upstream.

Approval mode is governed by Flagsmith too: `policy_auto_approve` defaults to OFF for supervised human sign-off, and when ON it auto-applies proposals only if all four Zero-Collateral Safety Guard checks pass on the offline replay.

## Architecture

```mermaid
flowchart LR
    clients["MCP Clients<br/>finance-bot, infra-bot, Cursor, Claude Code"]
    operators["Operators / UI<br/>Bearer Auth + CORS"]
    subgraph breaker["Breaker Go Binary"]
        proxy["MCP Gateway (/mcp)<br/>Bearer Auth, Trait Trust Boundary & Multi-Upstream Router"]
        poller["Session-Scoped Poller<br/>(0 idle calls)"]
        api["HTTP API (/api/*)<br/>Operator Auth, Reviews, Deployments & Verify"]
        engine["Flagsmith Go SDK v5 Offline Engine<br/>Honest Replay + Drift Check + Guard"]
    end
    pg["Postgres 16"]
    upstreams["Upstream MCP Servers (stdio)<br/>store-mcp, example-infra-mcp, example-notify-mcp, custom"]
    edge["Flagsmith Edge API"]
    mgmt["Flagsmith Management API<br/>(v1 / v2 publishes)"]
    gemini["Gemini"]

    clients -->|Authorization + tools/list & tools/call| proxy
    operators -->|Bearer Token + REST / SSE| api
    proxy -->|admitted calls routed by tool name| upstreams
    proxy -->|live flag & cohort evaluation| edge
    proxy -->|runs, calls, dependency metadata & policy revision| pg
    poller -->|sync while clients/batches active| edge
    poller -->|tools/list_changed| proxy
    api -->|traces, reviews, deployments & verify| pg
    api -->|draft policy ops + discovered tool catalog| gemini
    api -->|offline replay, hashes & guard checks| engine
    edge -->|environment document| engine
    api -->|baseline-checked approve, apply or revert| mgmt
```

## Honest Replay (Policy Decision vs. Workflow Prediction)

Every `DryRunItem` returned by `POST /api/dry-run`, `POST /api/assistant/draft`, or `POST /api/reviews` separates what the policy engine directly decides from what Breaker predicts will happen to subsequent steps in that run:

- **`policy_decision`**: Direct Flagsmith evaluation of the call under the candidate policy (`ALLOWED`, `BLOCKED_KILL_SWITCH`, `BLOCKED_REMOTE_CONFIG`, `BLOCKED_RATE_LIMIT`, or `BLOCKED_EVALUATION_ERROR`).
- **`workflow_prediction`**: Predicted execution outcome across the multi-step trace:
  - `WOULD_RUN`: Call is allowed (or was unblocked) and has no blocked upstream dependency.
  - `BLOCKED_BY_POLICY`: Call itself is denied by the candidate policy (`policy_decision` is `BLOCKED_*`).
  - `CANCELLED_BY_DEPENDENCY`: Call is allowed on its own, but carries explicit dependency metadata pointing to an earlier step in the same run that is `BLOCKED_BY_POLICY` or `CANCELLED_BY_DEPENDENCY` (`cancelled_by_step` points to the root blocked step).
  - `UNKNOWN_AFTER_BLOCK`: An earlier step in the same run was newly blocked (`before_decision == "ALLOWED"` and `policy_decision != "ALLOWED"`), and this later step either lacks explicit dependency metadata (`unknown`) or depends on a step whose own outcome is `UNKNOWN_AFTER_BLOCK`.

To declare step dependencies from external MCP clients, send request headers on `tools/call`:

| Header | Values | Behavior |
| --- | --- | --- |
| `X-Dependency-Kind` | `dependent`, `independent`, `unknown` | Defaults to `unknown` when omitted or unrecognized. `independent` steps stay `WOULD_RUN` after an earlier block; `unknown` steps become `UNKNOWN_AFTER_BLOCK` instead of guessing cancellation. |
| `X-Depends-On-Step` | Positive integer (`1`, `2`, ...) | References the 1-based `step_index` within the same run when `X-Dependency-Kind: dependent`. |

Previews bound replay to the most recent `200` runs (`MaxReplayRuns`) and `2000` calls (`MaxReplayCalls`), and freeze the exact `reviewed_call_ids` on the persisted review. When approving or applying a review, Breaker replays those frozen `reviewed_call_ids` rather than whatever new live traffic arrived afterward, so ongoing `/mcp` traffic does not invalidate pending reviews.

`DryRunReport` summarizes counts separately in `blocked_count`, `cancelled_followups_count`, `unknown_followups_count`, `preserved_count`, `unblocked_count`, and `still_blocked_count`.

## Immutable Policy Reviews, Drift Safety & Operator Auth

Breaker persists an immutable `policy_reviews` record whenever a preview is created (`POST /api/reviews`, `POST /api/dry-run`, or `POST /api/assistant/draft`), capturing:

- **`baseline_env_revision`**: Deterministic SHA-256 hash of the normalized Flagsmith environment document (`project_id`, `environment_id`, `updated_at`, `flags`, `segments`, `overrides`).
- **`trace_fingerprint`**: Deterministic SHA-256 hash of the ordered replayed runs, calls, arguments, traits, and dependency metadata.
- **`reviewed_call_ids`**: Frozen list of `tool_calls.id` values included in the review's replay.
- **`report_hash`**: Deterministic SHA-256 hash over `baseline_env_revision`, `trace_fingerprint`, canonical `ops`, and the full `DryRunReport`.
- **`reviewed_by`**: Operator identifier recorded on approval (and copied to `approved_by` on `policy_deployments`).

### Operator authentication & CORS (`BREAKER_OPERATOR_TOKENS`, `CORS_ORIGINS`)

- **Authenticated `/api/*` mode (`BREAKER_OPERATOR_TOKENS`)**: Set `BREAKER_OPERATOR_TOKENS` to a JSON array of `{"token": "...", "operator_id": "..."}` entries. Every `/api/*` read and write (including `GET /api/events` SSE, `GET /api/traces`, `GET /api/reviews`, `POST /api/reviews/{id}/approve`, `POST /api/policies/apply`, and `GET /api/deployments/{id}/verify`) requires `Authorization: Bearer <token>` verified in constant time. `reviewed_by` and `approved_by` are derived server-side from the authenticated token's `operator_id`—client-supplied `reviewed_by` fields and `X-Operator-Id` headers are ignored.
- **Open local dev mode**: When `BREAKER_OPERATOR_TOKENS` is unset, `/api/*` is unauthenticated and `reviewed_by` falls back to the request body `reviewed_by`, `X-Operator-Id` header, or `"operator"`.
- **Browser origins (`CORS_ORIGINS`)**: Comma-separated list of explicit allowed origins (for example, `http://localhost:5173,http://127.0.0.1:5173`). Disallowed cross-origin non-GET requests to `/api/*` are rejected with `403 Forbidden`.

### Review & approval endpoints

| Endpoint | Behavior |
| --- | --- |
| `GET /api/reviews` | List policy reviews ordered newest-first. |
| `POST /api/reviews` | Simulate `ops` against current Flagsmith state and bounded recent traces, then persist a `pending` review and return `{review, dry_run}`. |
| `GET /api/reviews/{id}` | Fetch a single policy review by ID. |
| `POST /api/reviews/{id}/approve` | Re-fetch Flagsmith and the review's frozen `reviewed_call_ids`, recompute `baseline_env_revision`, `trace_fingerprint`, and `report_hash`, and publish if unchanged. |
| `POST /api/policies/apply` | Requires `review_id` (plus optional `expected_report_hash` and `ops`). Verifies the review is `pending` and matches `ops` and `expected_report_hash` before running the same drift-checked publish path. |

### Drift detection & pre-publish concurrency safety

If Flagsmith policy state or the frozen trace set changes between review creation and approval/apply—or if a concurrent edit lands in Flagsmith immediately before publish (`ManagementClient.ApplyOpsWithBaselineCheck` re-fetches the live environment document under the server's `mutations` mutex and returns `ErrBaselineDrifted` on mismatch):

1. No Flagsmith write is executed.
2. The stale review is atomically marked `superseded` (`superseded_by_review_id` linked to the replacement).
3. A fresh `pending` review and updated `DryRunReport` (recomputed over current Flagsmith state and current bounded traces) are persisted and returned with HTTP `409 Conflict`:

```json
{
  "error": "Policy state or replay impact changed since review; review and approve the updated preview",
  "code": "REVIEW_DRIFTED",
  "superseded_review_id": 12,
  "fresh_review": { "...": "..." },
  "dry_run": { "...": "..." }
}
```

## Generic Policy Rules, Tool Catalog & Safety Guard

### Tool policy schema (`policy_<tool>`)

Every `policy_<tool>` flag supports a JSON `remote_config` object containing a required `fallback_message` and at least one enforcement rule:

- **`max_amount`**: Non-negative number cap compared against `args.amount` (or resolved `amount` trait).
- **`blocked_envs`**: Non-empty array of environment strings (lowercased, matched against resolved `env`).
- **`arg_rules`**: Non-empty array of `{"field": "...", "allowed_values": [...], "blocked_values": [...]}` rules applied directly to `tools/call` arguments:
  - Values in `allowed_values` and `blocked_values` must be typed scalars only (`string`, `boolean`, or finite number—never objects, arrays, or `null`; numeric comparison uses exact rational equality).
  - Missing fields **fail** `allowed_values` rules and **pass** `blocked_values` rules.

`agent_guardrails` supports `{"max_actions_per_run": <non-negative int>}` (ignored for `send_message`).

### Rule Assistant & discovered tool catalog

When `POST /api/assistant/draft` runs without an explicit `tools` list in the request body, Breaker automatically injects `gateway.ToolCatalog()` (`name`, `description`, `read_only_hint`, and `input_schema` from every connected upstream MCP server) into the Rule Assistant prompt so natural-language policy drafts target real tool names and argument schemas.

### Zero-Collateral Safety Guard (`policy_auto_approve`)

`policy_auto_approve` is operator-managed in Flagsmith (proposals targeting it are rejected by validation) and defaults to OFF. When ON, Breaker auto-applies a drafted proposal only if all four deterministic checks pass on its offline dry run:

1. `no_self_escalation`: No operation targets `policy_auto_approve`.
2. `no_safe_tool_blocks`: Zero calls to protected tools are blocked. The protected set combines `BREAKER_PROTECTED_TOOLS` (comma-separated operator-configured critical tool names) and trusted upstream MCP `ToolAnnotations.ReadOnlyHint` tools (defaulting to `read_data` and `send_message` when both are empty).
3. `no_vip_regressions`: Zero calls for protected tiers (`vip`) are blocked.
4. `addresses_target_risk`: At least one historical call is newly blocked (and the attached `incident_call_id`, if provided, is blocked).

## Post-Publish Deployment Verification

After a deployment is published, query `GET /api/deployments/{id}/verify` to evaluate how live `/mcp` traffic behaved under that deployment's `effective_policy_revision`:

- Breaker attributes live tool calls to the active `effective_policy_revision` at call admission time and compares live outcomes against the deployment's expected policy scope.
- The response reports `matching_attempts`, `blocked_count`, `unexpected_allows`, `preserved_allowed_count`, and `status`:
  - `verified`: Live matching traffic matched the deployed policy with zero `unexpected_allows`.
  - `regression_detected`: One or more live calls matching the deployed policy resulted in `unexpected_allows`.
  - `insufficient_evidence`: No matching live attempts have been observed under that deployment's revision yet.

## Multi-Upstream MCP Proxy, Session-Scoped Revocation & Trust Boundary

### Multi-upstream routing (`UPSTREAMS` vs. `UPSTREAM_CMD`)

Configure one or more stdio MCP upstreams in `.env` or environment variables:

- **`UPSTREAMS`**: JSON array of `{"name": "...", "command": "..."}` entries. Takes precedence over `UPSTREAM_CMD`.
- **`UPSTREAM_CMD`**: Single stdio server command string (named `upstream`).
- **Default**: When both are unset, Breaker launches its built-in `store-mcp` (`./breaker store-mcp`) and attaches `RecordTraitResolver` for `ops_records` lookups.

At startup, Breaker connects to every configured upstream, discovers its tools (including `InputSchema` and `ToolAnnotations.ReadOnlyHint`), and **fails fast** if two upstreams share the same `name` or expose the same tool name (`duplicate tool name ... exposed by upstreams`). Incoming `tools/call` requests are routed directly to the upstream session that owns the tool.

### Session-scoped polling & admission-time kill-switch semantics

- **Zero idle Flagsmith calls**: `Poller` tracks an active refcount via `Acquire`/`Release` wired to connected MCP client sessions (`Gateway.AttachPoller`) and active demo batches. When no MCP client sessions are connected and no demo batch is running, background Flagsmith polling stops completely.
- **`tools/list_changed` push**: While MCP clients or demo batches are active, `Poller` polls Flagsmith Edge (default 2s interval), syncs `tool_*` visibility, and notifies connected sessions via `tools/list_changed` whenever a tool is enabled or hidden.
- **In-flight vs. post-flip denial**: Policy and kill-switch checks execute strictly at call admission inside `guardCall`. Once an admitted call is forwarded to its upstream MCP server, it runs to completion without mid-flight cancellation (never half-aborted mid-side-effect). Any new call arriving after a `tool_*` kill switch flips OFF is immediately rejected with `BLOCKED_KILL_SWITCH`, even if a stale client ignores `tools/list_changed`.

### Client bearer auth & demo runner token (`BREAKER_CLIENT_TOKENS`, `BREAKER_DEMO_CLIENT_TOKEN`)

- **Open local dev mode (default)**: Leaving `BREAKER_CLIENT_TOKENS` unset allows unauthenticated `/mcp` connections for local experimentation and trusts `X-Agent-Id`, `X-Env`, and `X-Trait-*` headers.
- **Authenticated `/mcp` mode (`BREAKER_CLIENT_TOKENS`)**: Setting `BREAKER_CLIENT_TOKENS` to a JSON array of credentials enforces `Authorization: Bearer <token>` on `/mcp` using constant-time token comparison (`401 Unauthorized` on missing or invalid tokens):

```json
[
  {
    "token": "ops-prod-secret",
    "agent_id": "infra-bot",
    "allowed_envs": ["staging", "prod"],
    "account_tier": "standard",
    "trusted_traits": {"team": "platform"}
  }
]
```

For verified tokens, Breaker:
- Overrides `agent_id` with the server-bound `agent_id` from the credential.
- Strips client-supplied `X-Trait-Account-Tier` (`account_tier`) so callers cannot self-elevate to VIP.
- Applies server-bound `trusted_traits` and `account_tier`.
- Rejects calls targeting an `X-Env` or resolved `env` outside `allowed_envs` (when `allowed_envs` is non-empty).

When `BREAKER_CLIENT_TOKENS` is set, set `BREAKER_DEMO_CLIENT_TOKEN` to an explicit scoped client token so the built-in demo batch runner (`POST /api/demo/run-batch`) can authenticate against `/mcp`; if `BREAKER_CLIENT_TOKENS` is enabled and `BREAKER_DEMO_CLIENT_TOKEN` is unset, `StartBatch` refuses to run (`missing runner client token`).

## Standalone External MCP Upstreams & Verification

Two standalone stdio MCP servers live in `cmd/` for testing real multi-upstream policy enforcement and verifying that blocked calls never execute upstream:

| Binary | Tools | JSONL execution log |
| --- | --- | --- |
| `cmd/example-infra-mcp` | `purge_cache` (`cluster`, `env`, optional `reason`), `read_cache_status` (`cluster`, `env`, `ReadOnlyHint: true`) | `--log <path>` or `INFRA_MCP_LOG_PATH` |
| `cmd/example-notify-mcp` | `send_confirmation` (`channel`, `message`, optional `ref_id`), `post_incident_update` (`channel`, `message`, optional `incident_id`) | `--log <path>` or `NOTIFY_MCP_LOG_PATH` |

Each executed tool call appends a JSONL line (`{"server", "tool", "args", "timestamp"}`) to the configured log file. Wire both into Breaker via `UPSTREAMS`:

```sh
UPSTREAMS='[{"name":"infra","command":"go run ./cmd/example-infra-mcp --log /tmp/breaker-infra.jsonl"},{"name":"notify","command":"go run ./cmd/example-notify-mcp --log /tmp/breaker-notify.jsonl"}]' ./breaker serve
```

Run the end-to-end prediction-vs-reality test covering honest replay, drift-safe review approval, dual external upstreams, JSONL execution verification, and bearer trust boundaries:

```sh
go test -v -race -run TestPredictionVsRealityTwoExternalUpstreams ./internal/api
```

## How Breaker uses Flagsmith (8 flags / 3 segments)

Breaker provisions **8 flags** and **3 segments** on the Flagsmith Cloud free plan and uses the open-source Flagsmith Go SDK v5. [Flagsmith pricing](https://www.flagsmith.com/pricing) · [Flagsmith open source](https://www.flagsmith.com/open-source)

| Flagsmith baseline | Default state & config | What Breaker does with it |
| --- | --- | --- |
| Tool kill switches (`tool_read_data`, `tool_send_message`, `tool_transfer_funds`, `tool_modify_infra`) | All 4 ON by default | Turning any `tool_*` flag OFF hides that tool from `tools/list`, emits `tools/list_changed` to connected agents, and rejects direct calls at admission with `BLOCKED_KILL_SWITCH`. Segment overrides are disallowed on `tool_transfer_funds`. |
| `policy_transfer_funds` | ON; default `{"max_amount":500,...}`; `vip_accounts` override `{"max_amount":250,...}` | Enforces `max_amount`, `blocked_envs`, and `arg_rules` for `transfer_funds` across `vip_accounts` and `standard_accounts`. |
| `policy_modify_infra` | ON; `{"blocked_envs":["prod"],...}` | Enforces `blocked_envs: ["prod"]` (alongside `prod_env`), `max_amount`, and `arg_rules` for `modify_infra`. |
| `agent_guardrails` | ON; `{"max_actions_per_run":6}` | Enforces `max_actions_per_run` per run (excluding `send_message`), returning `BLOCKED_RATE_LIMIT` once reached. |
| `policy_auto_approve` | OFF (operator-managed) | Cannot be modified by AI proposals. When ON, Breaker auto-applies drafted proposals only if all 4 Zero-Collateral Safety Guard checks pass on the offline dry run. |
| Segments (`vip_accounts`, `standard_accounts`, `prod_env`) | `account_tier == "vip"`, `account_tier == "standard"`, `env == "prod"` | Target segment overrides for tiered transfer limits, production environment guards, and VIP regression checks. |

Policy precedence is **kill switch** (`tool_*`) > **protected VIP override** (`vip_accounts`) > **ordinary segment or default policy** (`policy_*`) > **action cap** (`agent_guardrails`).

## Quickstart (3 env vars)

You'll need Go 1.27+, Docker Compose, a Flagsmith project/environment, and a Google AI Studio key.

```sh
docker compose up -d
cp .env.example .env
```

Postgres 16 listens on port `5439`. Breaker's default `DATABASE_URL` matches the Compose service. In `.env`, fill in these three values:

| Variable | Where to get it |
| --- | --- |
| `FLAGSMITH_SERVER_KEY` | Server-side SDK key for your Flagsmith environment, starting with `ser.`. |
| `FLAGSMITH_ORG_API_KEY` | Flagsmith organization API key used to manage flags, segments, and versioned publishes. |
| `GEMINI_API_KEY` | Google AI Studio key. The default model is `gemini-3.5-flash-lite`. |

See [`.env.example`](.env.example) for optional security and routing settings (`UPSTREAMS`, `BREAKER_CLIENT_TOKENS`, `BREAKER_DEMO_CLIENT_TOKEN`, `BREAKER_OPERATOR_TOKENS`, `BREAKER_PROTECTED_TOOLS`, `CORS_ORIGINS`).

Build the Go binary, provision Flagsmith and Postgres, and start the server:

```sh
go build -o breaker ./cmd/breaker
./breaker verify-flagsmith && ./breaker setup
./breaker serve
```

Check the running server with `curl http://127.0.0.1:3001/healthz`. `./breaker setup` seeds 10 demo ops records and 6 historical runs (15 tool calls) in Postgres, and provisions the 8 flags and 3 segments in Flagsmith.

## Connecting external MCP clients

Point any Streamable HTTP MCP client at `http://127.0.0.1:3001/mcp`. In open local dev mode (`BREAKER_CLIENT_TOKENS` unset), Breaker maps `X-Trait-*` headers to Flagsmith traits (for example, `X-Trait-Account-Tier` becomes `account_tier`), alongside `X-Agent-Id` (`agent_id`), `X-Env` (`env`), `X-Dependency-Kind`, and `X-Depends-On-Step`. When querying the bundled `store-mcp`, resolved record attributes also supply `account_tier`, `env`, `resource_kind`, and `amount`. When `BREAKER_CLIENT_TOKENS` is set, include `Authorization: Bearer <token>`.

In Cursor, add this to `.cursor/mcp.json`: [Cursor MCP docs](https://cursor.com/docs/mcp)

```json
{
  "mcpServers": {
    "breaker": {
      "url": "http://127.0.0.1:3001/mcp",
      "headers": {
        "X-Trait-Account-Tier": "standard",
        "X-Agent-Id": "cursor-ops",
        "X-Env": "prod"
      }
    }
  }
}
```

For Claude Code, register the same endpoint via the CLI: [Claude Code MCP docs](https://code.claude.com/docs/en/mcp)

```sh
claude mcp add --transport http breaker http://127.0.0.1:3001/mcp \
  --header 'X-Trait-Account-Tier: standard' \
  --header 'X-Agent-Id: cursor-ops' \
  --header 'X-Env: prod'
```

## HTTP API

When `BREAKER_OPERATOR_TOKENS` is set, all `/api/*` routes require `Authorization: Bearer <token>`.

| Workflow | Endpoints |
| --- | --- |
| Health check | `GET /healthz` |
| Inspect traces and current policy | `GET /api/traces`, `GET /api/flagsmith/state`, `GET /api/records` |
| Draft, replay, and review policies | `POST /api/assistant/draft`, `POST /api/dry-run`, `GET /api/reviews`, `POST /api/reviews`, `GET /api/reviews/{id}` |
| Drift-safe approve, apply, revert, and verify | `POST /api/reviews/{id}/approve`, `POST /api/policies/apply` (`review_id` required, optional `expected_report_hash`), `GET /api/deployments`, `GET /api/deployments/{id}/verify`, `POST /api/policies/{id}/revert` |
| Observe and control the live demo | `GET /api/events` (SSE), `GET /api/demo/status`, `POST /api/demo/run-batch`, `POST /api/demo/pause`, `POST /api/demo/resume`, `POST /api/demo/stop`, `POST /api/demo/reset` |

## Project layout & tests

| Path | What lives there |
| --- | --- |
| `cmd/breaker` | CLI (`serve`, `store-mcp`, `setup`, `verify-flagsmith`) and HTTP server wiring |
| `cmd/example-infra-mcp` | Standalone stdio MCP server (`purge_cache`, `read_cache_status`) with JSONL execution logging |
| `cmd/example-notify-mcp` | Standalone stdio MCP server (`send_confirmation`, `post_incident_update`) with JSONL execution logging |
| `internal/config` | Environment config loading and validation (`UPSTREAMS`, `UPSTREAM_CMD`, `BREAKER_CLIENT_TOKENS`, `BREAKER_DEMO_CLIENT_TOKEN`, `BREAKER_OPERATOR_TOKENS`, `BREAKER_PROTECTED_TOOLS`, `CORS_ORIGINS`) |
| `internal/mcp` | Streamable HTTP proxy, multi-upstream router, bearer trust boundary, trait resolution, session-scoped flag poller, and built-in stdio ops store |
| `internal/flagsmith` | Edge and Management API clients, offline SDK replay, baseline/trace/report hashing, generic policy parser (`max_amount`, `blocked_envs`, `arg_rules`), and Zero-Collateral Guard |
| `internal/copilot`, `internal/llm`, `internal/runner` | Natural-language rule drafting with discovered tool catalog, Gemini client, and live multi-agent batch runner |
| `internal/api`, `internal/db`, `internal/seed` | REST/SSE API, operator auth, CORS, immutable policy reviews, deployment verification, Postgres repository/schema, and seeded demo data |

With Postgres 16 running on port `5439`, run the full Go test suite with race detection:

```sh
go test -race ./...
```
