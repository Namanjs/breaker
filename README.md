# Breaker

**See what a policy change will affect before shipping, approve the exact reviewed state, enforce it across real MCP upstreams, and verify what went live.**

Breaker is a Streamable HTTP MCP gateway and Flagsmith policy engine that sits between AI agents and upstream MCP tool servers.

## The problem & how Breaker works

An ops agent (`infra-bot`) tries to purge a `prod` cache with `purge_cache` or `modify_infra`, or a finance agent (`finance-bot`) attempts a $400 `transfer_funds` call. You want Standard transfers over $50 escalated to a human while VIP accounts stay automated up to $250, and production infrastructure changes blocked outright—even when the model calls the tool anyway.

Before forwarding any `tools/call`, Breaker authenticates the client (when `BREAKER_CLIENT_TOKENS` is set), resolves traits (`account_tier`, `env`, `agent_id`, `amount`), evaluates live Flagsmith flags and segment overrides, and records every call in Postgres. Blocked calls never reach the upstream MCP server; Breaker returns a structured policy error to the agent instead.

To make policy changes safe before and during rollout:

1. **Draft & replay honestly**: Draft changes in plain English or structured ops, then run an offline **Dry Run** via the Flagsmith Go SDK v5 offline engine. Breaker separates each call's direct `policy_decision` from its `workflow_prediction` so unknown downstream dependencies are never mislabeled as guaranteed cancellations.
2. **Approve the exact reviewed state**: Every preview creates an immutable review record bound to `baseline_env_revision`, `trace_fingerprint`, and `report_hash`. If Flagsmith state or trace history drifts before approval or apply, Breaker rejects the stale approval with `409 Conflict` (`REVIEW_DRIFTED`) and issues a fresh replacement review.
3. **Enforce across real MCP upstreams**: Route tools across one or more stdio MCP servers (`UPSTREAMS` or `UPSTREAM_CMD`), push `tools/list_changed` to connected clients when `tool_*` kill switches flip, and deny post-flip calls immediately at admission while letting already-admitted upstream calls finish cleanly.
4. **Verify what went live**: Standalone MCP upstreams (`cmd/example-infra-mcp` and `cmd/example-notify-mcp`) write JSONL execution logs so end-to-end tests can verify that blocked calls never executed upstream.

Approval mode is governed by Flagsmith too: `policy_auto_approve` defaults to OFF for supervised human sign-off, and when ON it auto-applies proposals only if all four Zero-Collateral Safety Guard invariants pass on the offline replay.

## Architecture

```mermaid
flowchart LR
    clients["MCP Clients<br/>finance-bot, infra-bot, Cursor, Claude Code"]
    subgraph breaker["Breaker Go Binary"]
        proxy["MCP Gateway (/mcp)<br/>Bearer Auth, Trait Trust Boundary & Multi-Upstream Router"]
        poller["Session-Scoped Poller<br/>(0 idle calls)"]
        api["HTTP API<br/>REST + SSE + Reviews"]
        engine["Flagsmith Go SDK v5 Offline Engine<br/>Honest Replay + Drift Check + Guard"]
        experiment["Policy Experiments<br/>Synthetic traffic runner"]
    end
    pg["Postgres 16"]
    upstreams["Upstream MCP Servers (stdio)<br/>store-mcp, example-infra-mcp, example-notify-mcp, custom"]
    edge["Flagsmith Edge API"]
    mgmt["Flagsmith Management API<br/>(v1 / v2 publishes)"]
    gemini["Gemini"]

    clients -->|Authorization + tools/list & tools/call| proxy
    proxy -->|admitted calls routed by tool name| upstreams
    proxy -->|live flag & cohort evaluation| edge
    proxy -->|runs, calls & dependency metadata| pg
    poller -->|sync while clients/batches active| edge
    poller -->|tools/list_changed| proxy
    api -->|traces, reviews, deployments & metrics| pg
    api -->|run 42 synthetic identities| experiment
    experiment -->|read, transfer & notify via /mcp| proxy
    api -->|draft policy ops| gemini
    api -->|offline replay, hashes & guard checks| engine
    edge -->|environment document| engine
    api -->|baseline-checked approve, promote or revert| mgmt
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

`DryRunReport` summarizes these counts separately in `blocked_count`, `cancelled_followups_count`, `unknown_followups_count`, `preserved_count`, `unblocked_count`, and `still_blocked_count`.

## Immutable Policy Reviews & Drift-Safe Approval

Breaker persists an immutable `policy_reviews` record whenever a preview is created (`POST /api/reviews`, `POST /api/dry-run`, or `POST /api/assistant/draft`), capturing:

- **`baseline_env_revision`**: Deterministic SHA-256 hash of the normalized Flagsmith environment document (`flags`, `segments`, `overrides`, `experiment_variants`, `updated_at`).
- **`trace_fingerprint`**: Deterministic SHA-256 hash of the ordered non-experiment runs, calls, arguments, traits, and dependency metadata replayed.
- **`report_hash`**: Deterministic SHA-256 hash over `baseline_env_revision`, `trace_fingerprint`, canonical `ops`, and the full `DryRunReport`.
- **`reviewed_by`**: Operator identifier from the request body (`reviewed_by`) or `X-Operator-Id` header (defaults to `"operator"`), also recorded as `approved_by` on the resulting `policy_deployments` row.

### Review & approval endpoints

| Endpoint | Behavior |
| --- | --- |
| `GET /api/reviews` | List policy reviews ordered newest-first. |
| `POST /api/reviews` | Simulate `ops` against current Flagsmith state and traces, then persist a `pending` review and return `{review, dry_run}`. |
| `GET /api/reviews/{id}` | Fetch a single policy review by ID. |
| `POST /api/reviews/{id}/approve` | Re-fetch Flagsmith and traces, recompute `baseline_env_revision`, `trace_fingerprint`, and `report_hash`, and publish if unchanged. |
| `POST /api/policies/apply` | Accepts optional `review_id` and/or `expected_report_hash` (plus `reviewed_by`). Verifies the review is `pending` and matches `ops` and `expected_report_hash` before publishing. |

### Drift detection & pre-publish concurrency safety

If Flagsmith policy state or stored traces change between review creation and approval/apply—or if a concurrent change lands in Flagsmith right before publish (`ManagementClient.ApplyOpsWithBaselineCheck` detects `ErrBaselineDrifted` after re-fetching the live environment document under the server's `mutations` mutex):

1. No Flagsmith write is executed.
2. The stale review is atomically marked `superseded` (`superseded_by_review_id` linked to the replacement).
3. A fresh `pending` review and updated `DryRunReport` are persisted and returned with HTTP `409 Conflict`:

```json
{
  "error": "Policy state or replay impact changed since review; review and approve the updated preview",
  "code": "REVIEW_DRIFTED",
  "superseded_review_id": 12,
  "fresh_review": { "...": "..." },
  "dry_run": { "...": "..." }
}
```

## Multi-Upstream Routing, Session-Scoped Revocation & Trust Boundary

### Multi-upstream routing (`UPSTREAMS` vs. `UPSTREAM_CMD`)

Configure one or more stdio MCP upstreams in `.env` or environment variables:

- **`UPSTREAMS`**: JSON array of `{"name": "...", "command": "..."}` entries. Takes precedence over `UPSTREAM_CMD`.
- **`UPSTREAM_CMD`**: Single stdio server command string (named `upstream`).
- **Default**: When both are unset, Breaker launches its built-in `store-mcp` (`./breaker store-mcp`) and attaches `RecordTraitResolver` for `ops_records` lookups.

At startup, Breaker connects to every configured upstream, discovers its tools, and **fails fast** if two upstreams share the same `name` or expose the same tool name (`duplicate tool name ... exposed by upstreams`). Incoming `tools/call` requests are routed directly to the upstream session that owns the tool.

### Session-scoped polling & admission-time kill-switch semantics

- **Zero idle Flagsmith calls**: `Poller` tracks an active refcount via `Acquire`/`Release` wired to connected MCP client sessions (`Gateway.AttachPoller`) and active demo batches. When no MCP client sessions are connected and no demo batch is running, background Flagsmith polling stops completely.
- **`tools/list_changed` push**: While ordinary MCP clients are connected, `Poller` polls Flagsmith Edge (default 2s interval), syncs `tool_*` visibility, and notifies connected sessions via `tools/list_changed` whenever a tool is enabled or hidden.
- **In-flight vs. post-flip denial**: Policy and kill-switch checks execute strictly at call admission inside `guardCall`. Once an admitted call is forwarded to its upstream MCP server, it runs to completion without mid-flight cancellation (never half-aborted mid-side-effect). Any new call arriving after a `tool_*` kill switch flips OFF is immediately rejected with `BLOCKED_KILL_SWITCH`, even if a stale client ignores `tools/list_changed`.

### Client bearer auth & trait trust boundary (`BREAKER_CLIENT_TOKENS`)

- **Open local dev mode (default)**: Leaving `BREAKER_CLIENT_TOKENS` unset allows unauthenticated `/mcp` connections for local experimentation and trusts `X-Agent-Id`, `X-Env`, and `X-Trait-*` headers.
- **Authenticated mode**: Setting `BREAKER_CLIENT_TOKENS` to a JSON array of credentials enforces `Authorization: Bearer <token>` on `/mcp` using constant-time token comparison (`401 Unauthorized` on missing or invalid tokens):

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
- Strips client-supplied `X-Trait-Account-Tier` (`account_tier`) and `X-Trait-Experiment-Cohort` (`experiment_cohort`) headers so callers cannot self-elevate to VIP or experiment cohorts.
- Applies server-bound `trusted_traits` and `account_tier`.
- Rejects calls targeting an `X-Env` or resolved `env` outside `allowed_envs` (when `allowed_envs` is non-empty).

## Standalone External MCP Upstreams & Verification

Two standalone stdio MCP servers live in `cmd/` for testing real multi-upstream policy enforcement and verifying that blocked calls never execute upstream:

| Binary | Tools | JSONL execution log |
| --- | --- | --- |
| `cmd/example-infra-mcp` | `purge_cache` (`cluster`, `env`, optional `reason`), `read_cache_status` (`cluster`, `env`) | `--log <path>` or `INFRA_MCP_LOG_PATH` |
| `cmd/example-notify-mcp` | `send_confirmation` (`channel`, `message`, optional `ref_id`), `post_incident_update` (`channel`, `message`, optional `incident_id`) | `--log <path>` or `NOTIFY_MCP_LOG_PATH` |

Each executed tool call appends a JSONL line (`{"server", "tool", "args", "timestamp"}`) to the configured log file. Wire both into Breaker via `UPSTREAMS`:

```sh
UPSTREAMS='[{"name":"infra","command":"go run ./cmd/example-infra-mcp --log /tmp/breaker-infra.jsonl"},{"name":"notify","command":"go run ./cmd/example-notify-mcp --log /tmp/breaker-notify.jsonl"}]' ./breaker serve
```

Run the end-to-end prediction-vs-reality test covering honest replay, drift-safe review approval, dual external upstreams, JSONL verification, and bearer trust boundaries:

```sh
go test -v -race -run TestPredictionVsRealityTwoExternalUpstreams ./internal/api
```

## How Breaker uses Flagsmith (100% Free / OSS)

Breaker provisions 9 flags and 4 segments on the Flagsmith Cloud free plan and uses the open-source Flagsmith Go SDK v5. [Flagsmith pricing](https://www.flagsmith.com/pricing) · [Flagsmith open source](https://www.flagsmith.com/open-source)

| Flagsmith feature | What Breaker does with it |
| --- | --- |
| Per-tool kill switches (`tool_read_data`, `tool_transfer_funds`, `tool_modify_infra`, `tool_send_message`) | Turning any `tool_*` flag OFF hides that tool from `tools/list`, emits `tools/list_changed` to connected agents, and rejects direct calls at admission with `BLOCKED_KILL_SWITCH`. |
| Segmented Remote Config policies (`policy_transfer_funds`, `policy_modify_infra`, `agent_guardrails`) | `policy_transfer_funds` enforces `max_amount` across `vip_accounts` ($250 override) and `standard_accounts` ($500 baseline until capped). `policy_modify_infra` enforces `blocked_envs: ["prod"]` alongside the `prod_env` segment. `agent_guardrails` enforces `max_actions_per_run`. |
| Percentage rollout (`rollout_20_pct`) | `tool_modify_infra` is OFF by default and enabled for the `rollout_20_pct` segment, letting Flagsmith assign identities to the 20% cohort. |
| Operator-managed autonomy gate (`policy_auto_approve`) | Defaults to OFF (human approval required) and cannot be modified by AI proposals. When ON, Breaker auto-applies a drafted change only if all 4 deterministic Zero-Collateral Safety Guard checks pass on the offline Dry Run (`no_self_escalation`, `no_safe_tool_blocks`, `no_vip_regressions`, `addresses_target_risk`). |
| Multivariate experiments (`experiment_transfer_policy`) | Flagsmith Edge assigns synthetic cohort identities to Control ($500), Strict ($50), or Balanced ($150 and 3 actions per run), with a 34% / 33% / 33% split. Breaker records per-call outcomes in Postgres and returns the aggregate results through its HTTP API. [Flagsmith multivariate flags](https://docs.flagsmith.com/managing-flags/core-management#multivariate-flags-abn) |
| Official Flagsmith Go SDK v5, offline mode | **Dry Run** clones the live environment document, applies candidate operations in memory, and replays stored calls with their original traits, separating `policy_decision` from `workflow_prediction` (`CANCELLED_BY_DEPENDENCY` vs. `UNKNOWN_AFTER_BLOCK`). |
| Management API (v1/v2 versioned publishes) | **Approve** / **Apply** verifies `baseline_env_revision` before writing through v1 feature-state endpoints or versioned feature publishes, depending on the environment. **Promote Winner** pushes the selected policy and turns the experiment off. **Revert** restores the saved pre-change flag states in one click. |

Flagsmith owns the policy configuration and variant assignment. Breaker computes task completion, blocked and allowed dollars, and other outcomes from its own Postgres traces. The Go SDK v5 exposes `GetExperimentFlag`, `TrackExposureEvent`, and `TrackEvent` for Flagsmith's warehouse-backed experimentation pipeline. Breaker uses Edge identity evaluation for assignment and has no warehouse dependency. [Flagsmith Experimentation setup](https://docs.flagsmith.com/experimentation/set-up-with-a-coding-agent) · [Go SDK v5](https://github.com/Flagsmith/flagsmith-go-client/tree/v5.7.0)

Policy precedence is **kill switch** (`tool_*`) > **protected VIP override** (`vip_accounts`) > **active cohort experiment** (`experiment_transfer_policy`) > **ordinary segment or default policy** (`policy_*`) > **stricter action cap**. The action cap is a final check and uses the lower applicable positive limit when both the environment and the variant supply one.

## Policy Experiments

The experiment runs 42 fixed synthetic accounts through the live MCP gateway and Flagsmith Edge with zero LLM calls. The workload includes 36 Standard transfers (12 each at $400, $90, and $35) and six $180 VIP transfers. Breaker derives the Flagsmith identity from the account ID and creates a fresh Postgres run ID each time. Each VIP transfer counts toward its assigned variant and uses the protected $250 `vip_accounts` override.

Three consecutive runs against Flagsmith Cloud after promoting and reverting Balanced produced these same assignments and outcomes. A fourth batch after **Reset Demo** reproduced them. The configured split is 34% Control, 33% Strict, and 33% Balanced.

| Variant | Runs (actual split) | Tasks completed | Dollars blocked | Dollars allowed | Routine transfers blocked | VIP protected | False positives |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Control | 14 (33.3%) | 14 (100.0%) | $0 | $3,190 | 0 | 2 | 0 |
| Strict | 14 (33.3%) | 6 (42.9%) | $1,340 | $355 | 6 | 1 | 0 |
| **Balanced (recommended)** | 14 (33.3%) | 10 (71.4%) | $1,600 | $895 | 0 | 3 | 0 |

Balanced blocked four $400 Standard transfers. It completed all of its $90 and $35 Standard transfers, and every variant allowed its assigned VIP transfers. Breaker recommends variants that blocked transfer dollars and recorded zero false positives. It prefers candidates with at least 50% task completion, then ranks by completion rate, fewest routine transfers blocked, and most dollars blocked.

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

Build the Go binary, provision Flagsmith and Postgres, and start the server:

```sh
go build -o breaker ./cmd/breaker
./breaker verify-flagsmith && ./breaker setup
./breaker serve
```

Check the running server with `curl http://127.0.0.1:3001/healthz`. `./breaker setup` seeds 10 demo ops records and 6 historical runs (15 tool calls) in Postgres, and provisions the 9 flags and 4 segments in Flagsmith.

## Connecting external MCP clients

Point any Streamable HTTP MCP client at `http://127.0.0.1:3001/mcp`. In open local dev mode (`BREAKER_CLIENT_TOKENS` unset), Breaker maps `X-Trait-*` headers to Flagsmith traits (for example, `X-Trait-Account-Tier` becomes `account_tier`), alongside `X-Agent-Id` (`agent_id`), `X-Env` (`env`), `X-Dependency-Kind`, and `X-Depends-On-Step`. When querying the bundled store, resolved record attributes also supply `account_tier`, `env`, `resource_kind`, and `amount`. When `BREAKER_CLIENT_TOKENS` is set, include `Authorization: Bearer <token>`.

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

| Workflow | Endpoints |
| --- | --- |
| Inspect traces and current policy | `GET /api/traces`, `GET /api/flagsmith/state`, `GET /api/records` |
| Draft, replay, and review policies | `POST /api/assistant/draft`, `POST /api/dry-run`, `GET /api/reviews`, `POST /api/reviews`, `GET /api/reviews/{id}` |
| Drift-safe approve, apply, and revert | `POST /api/reviews/{id}/approve`, `POST /api/policies/apply` (`review_id`, `expected_report_hash`), `GET /api/deployments`, `POST /api/policies/{id}/revert` |
| Observe the live demo | `GET /api/events` (SSE), `GET /api/demo/status`, `POST /api/demo/run-batch`, `POST /api/demo/pause`, `POST /api/demo/resume`, `POST /api/demo/stop`, `POST /api/demo/reset` |
| Run experiments and promote a variant | `GET /api/experiments`, `POST /api/experiments/run`, `POST /api/experiments/promote` |

## Project layout & tests

| Path | What lives there |
| --- | --- |
| `cmd/breaker` | CLI (`serve`, `store-mcp`, `setup`, `verify-flagsmith`) and HTTP server wiring |
| `cmd/example-infra-mcp` | Standalone stdio MCP server (`purge_cache`, `read_cache_status`) with JSONL execution logging |
| `cmd/example-notify-mcp` | Standalone stdio MCP server (`send_confirmation`, `post_incident_update`) with JSONL execution logging |
| `internal/config` | Environment config loading and validation (`UPSTREAMS`, `UPSTREAM_CMD`, `BREAKER_CLIENT_TOKENS`) |
| `internal/mcp` | Streamable HTTP proxy, multi-upstream router, bearer trust boundary, trait resolution, session-scoped flag poller, and built-in stdio ops store |
| `internal/flagsmith` | Edge and Management API clients, offline SDK replay, baseline/trace/report hashing, policy parser, and Zero-Collateral Guard |
| `internal/copilot`, `internal/llm`, `internal/runner` | Natural-language rule drafting, Gemini client, and live multi-agent batch runner |
| `internal/api`, `internal/db`, `internal/seed` | REST/SSE API, immutable policy review & deployment endpoints, Postgres repository/schema, and seeded demo data |
| `internal/experiments` | Synthetic MCP traffic runner and per-variant outcome metrics |

With Postgres 16 running on port `5439`, run the full Go test suite with race detection:

```sh
go test -race ./...
```
