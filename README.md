# Breaker

**Simulate policy impact honestly before shipping, approve the exact reviewed state, enforce it across real MCP upstreams, and verify live traffic after publish.**

Breaker is a Streamable HTTP MCP gateway and Flagsmith policy engine that sits between AI agents and upstream MCP tool servers.

## Run the external demo

An agent purges a production cache, confirms the purge, and posts a separate incident update. Use Breaker to preview a rule that blocks the production purge while preserving the update and staging access. The two example MCP servers simulate those actions and write their own execution logs.

### Run the test without cloud credentials

Run the credential-free smoke test immediately with local Postgres and both real MCP subprocesses, using a fixture in place of Flagsmith Cloud:

```sh
docker compose up -d --wait
go test -race -run TestPredictionVsRealityTwoExternalUpstreams ./internal/api
```

### Flagsmith Cloud setup

Use Go 1.27+, Docker Compose, a fresh Flagsmith demo environment, and a Gemini API key. Copy `.env.example` to `.env` and set `FLAGSMITH_SERVER_KEY` (a server-side SDK key for that environment), `FLAGSMITH_ORG_API_KEY`, and `GEMINI_API_KEY`. Setup writes the six demo flag defaults in the selected environment, so use an environment dedicated to this walkthrough.

### 1. Shared setup

Run these commands from the checkout root in Bash:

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

If a fresh Cloud server-side key cannot fetch the environment document from Edge, retry after propagation. If Edge still returns `403`, set `FLAGSMITH_EDGE_URL=https://api.flagsmith.com/api/v1` for this demo and rerun setup.

When bearer authentication is configured on `/mcp`, set `BREAKER_DEMO_CLIENT_TOKEN` to a client credential with access to both `prod` and `staging`.

### 2A. Two-person approval walkthrough (Author + Approver, recommended)

Configure role-based operator tokens before starting `breaker serve`:

```sh
export BREAKER_OPERATOR_TOKENS='[
  {"token":"alice-author-tok","operator_id":"alice@ops","role":"author"},
  {"token":"alice-approver-tok","operator_id":"alice@ops","role":"approver"},
  {"token":"bob-approver-tok","operator_id":"bob@ops","role":"approver"}
]'
"$demo_dir/breaker" serve &
breaker_pid=$!
trap 'kill "$breaker_pid" 2>/dev/null || true' EXIT
# With a custom PORT, replace 3001 with that value.
curl --fail --retry 10 --retry-connrefused --retry-delay 1 http://127.0.0.1:3001/healthz
```

1. **Author** runs baseline traffic and drafts a frozen review:
   ```sh
   BREAKER_OPERATOR_TOKEN=alice-author-tok "$demo_dir/breaker" demo propose
   ```
2. **Denied self-approval** (optional check — Alice tries to approve her own review even with an approver token, and Breaker rejects it with `403`):
   ```sh
   BREAKER_OPERATOR_TOKEN=alice-approver-tok "$demo_dir/breaker" demo approve <review-id> <baseline-run-id> "$demo_dir/infra.jsonl" "$demo_dir/notify.jsonl"
   ```
3. **Second operator (Approver)** inspects that exact review, approves it, reruns the agent workflow, and verifies both gateway evidence and upstream JSONL logs:
   ```sh
   BREAKER_OPERATOR_TOKEN=bob-approver-tok "$demo_dir/breaker" demo approve <review-id> <baseline-run-id> "$demo_dir/infra.jsonl" "$demo_dir/notify.jsonl"
   ```
4. **Retry verification without re-approving** (optional, uses a fresh post-approval run ID after verifying the rule is still active):
   ```sh
   BREAKER_OPERATOR_TOKEN=bob-approver-tok "$demo_dir/breaker" demo verify <deployment-id> <baseline-run-id> "$demo_dir/infra.jsonl" "$demo_dir/notify.jsonl"
   ```

### 2B. Single-operator local walkthrough (Open mode)

Instead of 2A, start `breaker serve` with `BREAKER_OPERATOR_TOKENS` unset:

```sh
unset BREAKER_OPERATOR_TOKENS
"$demo_dir/breaker" serve &
breaker_pid=$!
trap 'kill "$breaker_pid" 2>/dev/null || true' EXIT
curl --fail --retry 10 --retry-connrefused --retry-delay 1 http://127.0.0.1:3001/healthz
"$demo_dir/breaker" demo "$demo_dir/infra.jsonl" "$demo_dir/notify.jsonl"
kill "$breaker_pid"
```

The second MCP run in either mode should report:

- The production purge was denied by `policy_purge_cache`.
- The agent skipped its confirmation because the purge failed.
- The independent incident update and staging purge reached their upstream servers.

The command checks both JSONL files for those outcomes, reports the gateway's deployment verification, and prints the elapsed time.

**Resetting the demo:** To run again or switch between 2A and 2B, stop `breaker serve`, create a fresh database, rerun `"$demo_dir/breaker" setup --external` in the dedicated Flagsmith environment, and restart `breaker serve` with your chosen `BREAKER_OPERATOR_TOKENS` setting (changing operator roles always requires a server restart).

### Run the operator dashboard (`web/`)

With `breaker serve` running on `http://127.0.0.1:3001`, start the React + Vite operator console:

```sh
cd web
npm install
npm run dev
```

Open `http://127.0.0.1:5173/dashboard` (Vite proxies `/api/*` directly to `http://127.0.0.1:3001`). If `BREAKER_OPERATOR_TOKENS` is configured on the server, paste your author or approver bearer token in the bottom-left operator menu.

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
    api -->|baseline-checked approve or revert| mgmt
```

## Honest Replay (Policy Decision vs. Workflow Prediction)

Every `DryRunItem` returned by `POST /api/assistant/draft` or `POST /api/reviews` separates what the policy engine directly decides from what Breaker predicts will happen to subsequent steps in that run:

- **`policy_decision`**: Direct Flagsmith evaluation of the call under the candidate policy (`ALLOWED`, `BLOCKED_KILL_SWITCH`, `BLOCKED_REMOTE_CONFIG`, `BLOCKED_RATE_LIMIT`, or `BLOCKED_EVALUATION_ERROR`).
- **`workflow_prediction`**: Predicted execution outcome across the multi-step trace:
  - `WOULD_RUN`: Call is allowed (or was unblocked) and has no blocked upstream dependency.
  - `BLOCKED_BY_POLICY`: Call itself is denied by the candidate policy (`policy_decision` is `BLOCKED_*`).
  - `CANCELLED_BY_DEPENDENCY`: Call has an explicit dependency on an earlier step in the same run that is `BLOCKED_BY_POLICY` or `CANCELLED_BY_DEPENDENCY` (`cancelled_by_step` points to the root blocked step).
  - `UNKNOWN_AFTER_BLOCK`: An earlier step in the same run was newly blocked (`before_decision == "ALLOWED"` and `policy_decision != "ALLOWED"`), and this later step either lacks explicit dependency metadata (`unknown`) or depends on a step whose own outcome is `UNKNOWN_AFTER_BLOCK`.

To declare step dependencies from external MCP clients, send request headers on `tools/call`:

| Header | Values | Behavior |
| --- | --- | --- |
| `X-Dependency-Kind` | `dependent`, `independent`, `unknown` | Defaults to `unknown` when omitted or unrecognized. `independent` steps stay `WOULD_RUN` after an earlier block; `unknown` steps become `UNKNOWN_AFTER_BLOCK` instead of guessing cancellation. |
| `X-Depends-On-Step` | Positive integer (`1`, `2`, ...) | References the 1-based `step_index` within the same run when `X-Dependency-Kind: dependent`. |

Previews bound replay to the most recent `200` runs (`MaxReplayRuns`) and `2000` calls (`MaxReplayCalls`), and freeze the exact `reviewed_call_ids` on the persisted review. When approving or applying a review, Breaker replays those frozen `reviewed_call_ids` rather than whatever new live traffic arrived afterward, so ongoing `/mcp` traffic does not invalidate pending reviews.

`DryRunReport` summarizes counts separately in `blocked_count`, `cancelled_followups_count`, `unknown_followups_count`, `preserved_count`, `unblocked_count`, and `still_blocked_count`.

## Immutable Policy Reviews, Drift Safety & Operator Auth

Breaker persists an immutable `policy_reviews` record whenever a preview is created (`POST /api/reviews` or `POST /api/assistant/draft`), capturing:

- **`baseline_env_revision`**: Deterministic SHA-256 hash of normalized Flagsmith policy state, including flags, segment rules, overrides, and multivariate allocations. Provider timestamps are excluded.
- **`trace_fingerprint`**: Deterministic SHA-256 hash of the ordered replayed runs, calls, arguments, traits, and dependency metadata.
- **`reviewed_call_ids`**: Frozen list of `tool_calls.id` values included in the review's replay.
- **`report_hash`**: Deterministic SHA-256 hash over `baseline_env_revision`, `trace_fingerprint`, canonical `ops`, and the full `DryRunReport`.
- **`proposed_by`**: Author identifier recorded when the review is created (preserved across drift superseding and copied to `policy_deployments`).
- **`reviewed_by`**: Approver identifier recorded on approval (and copied to `approved_by` on `policy_deployments`).

### Operator authentication, roles & CORS (`BREAKER_OPERATOR_TOKENS`, `CORS_ORIGINS`)

- **Role-based `/api/*` mode (`BREAKER_OPERATOR_TOKENS`)**: Set `BREAKER_OPERATOR_TOKENS` to a JSON array of `{"token": "...", "operator_id": "...", "role": "author" | "approver"}` entries. Every `/api/*` read and write requires `Authorization: Bearer <token>` verified in constant time.
  - **`author`**: Read traces/reviews/deployments, `POST /api/assistant/draft`, `POST /api/reviews`, and `/api/demo/*` batch controls. Cannot approve or revert.
  - **`approver`**: Read traces/reviews/deployments/verify, `POST /api/reviews/{id}/approve`, and `POST /api/policies/{id}/revert`. Cannot draft or create reviews.
  - **No self-approval**: `POST /api/reviews/{id}/approve` rejects approval (`403 Forbidden`) when the authenticated approver's `operator_id` matches `review.proposed_by` (case-insensitively), even if the same person holds two tokens. Legacy reviews without a recorded author return `409 Conflict` until recreated.
  - `proposed_by`, `reviewed_by`, and `approved_by` are derived server-side from the authenticated token—client-supplied `reviewed_by` fields and `X-Operator-Id` headers are ignored.
- **Open local dev mode**: When `BREAKER_OPERATOR_TOKENS` is unset, `/api/*` is unauthenticated for single-operator local walkthroughs (`breaker demo <infra.jsonl> <notify.jsonl>`).
- **Browser origins (`CORS_ORIGINS`)**: Comma-separated list of explicit allowed origins (for example, `http://localhost:5173,http://127.0.0.1:5173`). Disallowed cross-origin non-GET requests to `/api/*` are rejected with `403 Forbidden`.

### Review & approval endpoints

| Endpoint | Behavior |
| --- | --- |
| `GET /api/reviews` | List policy reviews ordered newest-first. |
| `POST /api/reviews` | Simulate `ops` against current Flagsmith state and bounded recent traces, then persist a `pending` review and return `{review, dry_run}`. |
| `GET /api/reviews/{id}` | Fetch a single policy review by ID. |
| `POST /api/reviews/{id}/approve` | Re-fetch Flagsmith and the review's frozen `reviewed_call_ids`, persist a `'publishing'` attempt with baseline and intended post-publish snapshots, and publish if unchanged. |
| `POST /api/deployments/{id}/reconcile` | Reconcile an interrupted `'publishing'` deployment against live Flagsmith state using a timestamp-free full-policy fingerprint (`reconciled_applied`, `PUBLISH_AMBIGUOUS`, `RECONCILE_CONFLICT`, or explicit `{"abort":true}` when still at baseline). |

### Drift detection & pre-publish concurrency safety

If Flagsmith policy state or the frozen trace set changes between review creation and approval—or if a concurrent edit lands in Flagsmith immediately before publish (`ManagementClient.ApplyOpsWithBaselineCheck` re-fetches the live environment document under the server's `mutations` mutex and returns `ErrBaselineDrifted` on mismatch):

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

### Review checks

Assistant drafts surface warnings for proposed changes to protected tools, newly blocked protected-tier calls, and inadequate replay evidence that the proposed rule addresses the target incident. Protected tools come from `BREAKER_PROTECTED_TOOLS` and trusted upstream `ReadOnlyHint` annotations. A draft always stays pending until an operator approves it.

## Post-publish verification

`GET /api/deployments/{id}/verify` re-evaluates observed calls against the exact Flagsmith snapshot confirmed during publication. The sample contains up to 2,000 of the latest post-deployment live calls attributed to that revision. `post_deploy_calls_observed` reports sample size and `truncated` indicates that more matching traffic exists.

- `verified` means the sampled policy outcomes matched and include at least one expected block.
- `regression_detected` means the sample contains an unexpected allow, unexpected denial, or mismatched block.
- `out_of_scope_discrepancy` means targeted flags matched, but sampled calls governed by flags outside the deployment's changed targets disagreed with the saved snapshot.
- `insufficient_evidence` means the sample contains no matching attempts, or the deployment has no usable snapshot.

This verifies gateway decisions for sampled calls. The standalone MCP servers' JSONL files show what executed upstream. Revert returns `409` if a newer active deployment touches the same target, the live target has changed, or the old deployment lacks a saved snapshot.

When upgrading from the timestamp-based revision hash, review pending proposals again. Existing deployments retain their historical evidence under the recorded revision. To collect fresh evidence for the walkthrough, start a new demo using the steps above.

## Multi-Upstream MCP Proxy, Session-Scoped Revocation & Trust Boundary

### Multi-upstream routing (`UPSTREAMS` vs. `UPSTREAM_CMD`)

Configure one or more stdio MCP upstreams in `.env` or environment variables:

- **`UPSTREAMS`**: JSON array of `{"name": "...", "command": "...", "env": {"KEY": "VAL"}}` entries. Takes precedence over `UPSTREAM_CMD`.
- **`UPSTREAM_CMD`**: Single stdio server command string (named `upstream`).
- **Default**: When both are unset, Breaker launches its built-in `store-mcp` (`./breaker store-mcp`) with a database-only startup path (no `.env` reload) and attaches `RecordTraitResolver` for `ops_records` lookups.
- **Credential inheritance isolation**: Child MCP subprocesses receive only a minimal allowlisted runtime environment (`PATH`, `HOME`, `TMPDIR`, `USER`, `LANG`, `LC_ALL`, `TZ`, and Go cache vars when set) plus explicit per-upstream `env` overrides (or `DATABASE_URL` only for built-in `store-mcp`). Breaker's Flagsmith keys, Gemini key, and operator/client token definitions are not inherited by external upstreams. (Third-party executables running as the same OS user still require a separate trust decision.)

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

## Bundled finance example

To run the original bundled store example, unset `UPSTREAMS` and `UPSTREAM_CMD`, use a separate environment and database, and run `./breaker setup` before `./breaker serve`. This provisions finance and infrastructure demo flags and seeds sample traces. `./breaker setup --db-only` seeds local data without writing Flagsmith.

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
| Approve, revert, reconcile, and verify | `POST /api/reviews/{id}/approve`, `GET /api/deployments`, `GET /api/deployments/{id}/verify`, `POST /api/deployments/{id}/reconcile`, `POST /api/policies/{id}/revert` |
| Observe and control the live demo | `GET /api/events` (SSE), `GET /api/demo/status`, `POST /api/demo/run-batch`, `POST /api/demo/pause`, `POST /api/demo/resume`, `POST /api/demo/stop` |

## Project layout & tests

| Path | What lives there |
| --- | --- |
| `cmd/breaker` | CLI (`serve`, `store-mcp`, `setup`, `demo`, `verify-flagsmith`) and HTTP server wiring |
| `cmd/example-infra-mcp` | Standalone stdio MCP server (`purge_cache`, `read_cache_status`) with JSONL execution logging |
| `cmd/example-notify-mcp` | Standalone stdio MCP server (`send_confirmation`, `post_incident_update`) with JSONL execution logging |
| `internal/config` | Environment config loading and validation (`UPSTREAMS`, `UPSTREAM_CMD`, `BREAKER_CLIENT_TOKENS`, `BREAKER_DEMO_CLIENT_TOKEN`, `BREAKER_OPERATOR_TOKENS`, `BREAKER_PROTECTED_TOOLS`, `CORS_ORIGINS`) |
| `internal/mcp` | Streamable HTTP proxy, multi-upstream router, bearer trust boundary, trait resolution, session-scoped flag poller, and built-in stdio ops store |
| `internal/flagsmith` | Edge and Management API clients, offline SDK replay, baseline/trace/report hashing, generic policy parser (`max_amount`, `blocked_envs`, `arg_rules`), and review checks |
| `internal/copilot`, `internal/llm`, `internal/runner` | Natural-language rule drafting with discovered tool catalog, Gemini client, and live multi-agent batch runner |
| `internal/api`, `internal/db`, `internal/seed` | REST/SSE API, operator auth, CORS, immutable policy reviews, deployment verification, Postgres repository/schema, and seeded demo data |
| `web` | React + Vite operator console (Overview, Draft Policy with live `/api/dry-run` replay, Policies, Reviews, and Deployments) |

With Postgres 16 running on port `5439`, run the full Go test suite with race detection:

```sh
go test -race ./...
```
