# Breaker

**Live circuit breakers, offline dry runs, and Flagsmith-governed autonomy for MCP AI agents.**

## The problem & how Breaker works

A finance agent (`finance-bot`) picks up a delayed vendor settlement and calls `transfer_funds` for $400, or an ops agent (`infra-bot`) tries to purge a `prod` cache with `modify_infra`. You want Standard transfers over $50 escalated to a human while VIP accounts stay automated up to $250, and production infrastructure changes blocked outright. Those limits have to hold even when the model calls the tool anyway.

Breaker sits between any MCP client and its upstream tool server, using Flagsmith as the live policy engine. Before forwarding a tool call, Breaker resolves the call's traits (`account_tier`, `env`, `agent_id`, `amount`) and evaluates the active Flagsmith flags and segment overrides. Blocked calls never reach the upstream tool; Breaker returns a structured escalation message to the agent instead.

You can draft new policies in plain English, run an offline **Dry Run** against recorded agent runs via the Flagsmith Go SDK v5 offline engine, and catch downstream cancelled follow-ups (such as `send_message` confirmations that depended on a blocked transfer) before touching production. For emergency stops, flipping a `tool_*` kill switch in Flagsmith blocks direct calls and pushes `tools/list_changed` so connected agents drop the tool from their active toolset immediately. Approval mode is governed by Flagsmith too: `policy_auto_approve` defaults to OFF for supervised human sign-off, and when flipped ON it auto-applies proposals only if all four Zero-Collateral Safety Guard invariants pass on the offline replay.

## Architecture

```mermaid
flowchart LR
    clients["MCP Clients<br/>finance-bot, infra-bot, Cursor, Claude Code"]
    subgraph breaker["Breaker Go Binary"]
        proxy["MCP Proxy<br/>Streamable HTTP (/mcp)"]
        console["Embedded 2-Mode Console<br/>Inspect & Rules + Live Circuit"]
        engine["Flagsmith Go SDK v5 Offline Engine<br/>+ Zero-Collateral Guard"]
    end
    pg["Postgres 16"]
    upstream["Upstream MCP Server<br/>(stdio)"]
    edge["Flagsmith Edge API"]
    mgmt["Flagsmith Management API<br/>(v1 / v2 publishes)"]
    gemini["Gemini"]

    clients -->|tools/list & tools/call| proxy
    proxy -->|allowed calls over stdio| upstream
    proxy -->|live traits & flag evals| edge
    proxy -->|runs & call traces| pg
    upstream -->|ops records & state| pg
    console -->|traces & deployments| pg
    console -->|draft policy ops| gemini
    console -->|offline replay & guard checks| engine
    edge -->|environment document| engine
    console -->|approve or 1-click revert| mgmt
```

## How Breaker uses Flagsmith (100% Free / OSS)

Breaker ships with 8 flags and 4 segments provisioned onto the Flagsmith Cloud free plan and the open-source Flagsmith Go SDK v5. [Flagsmith pricing](https://www.flagsmith.com/pricing) · [Flagsmith open source](https://www.flagsmith.com/open-source)

| Flagsmith feature | What Breaker does with it |
| --- | --- |
| Per-tool kill switches (`tool_read_data`, `tool_transfer_funds`, `tool_modify_infra`, `tool_send_message`) | Turning any `tool_*` flag OFF hides that tool from `tools/list`, broadcasts `tools/list_changed` to connected agents, and rejects direct calls with a circuit-tripped error. |
| Segmented Remote Config policies (`policy_transfer_funds`, `policy_modify_infra`, `agent_guardrails`) | `policy_transfer_funds` enforces `max_amount` across `vip_accounts` ($250 override) and `standard_accounts` ($500 baseline until capped). `policy_modify_infra` enforces `blocked_envs: ["prod"]` alongside the `prod_env` segment. `agent_guardrails` enforces `max_actions_per_run`. |
| Percentage rollout (`rollout_20_pct`) | `tool_modify_infra` is OFF by default and enabled for the `rollout_20_pct` segment, letting Flagsmith assign identities to the 20% cohort. |
| Operator-managed autonomy gate (`policy_auto_approve`) | Defaults to OFF (human approval required) and cannot be modified by AI proposals. When ON, Breaker auto-applies a drafted change only if all 4 deterministic Zero-Collateral Safety Guard checks pass on the offline Dry Run (`no_self_escalation`, `no_safe_tool_blocks`, `no_vip_regressions`, `addresses_target_risk`). |
| Official Flagsmith Go SDK v5, offline mode | **Dry Run** clones the live environment document, applies candidate operations in memory, and replays stored calls with their original traits, marking dependent follow-ups as `CANCELLED_DOWNSTREAM`. |
| Management API (v1/v2 versioned publishes) | **Approve & Push to Flagsmith** writes changes through the Management API using versioned environment publishes where supported. **Revert** restores the saved pre-change flag state in one click. |

Breaker has no rules database of its own. Every kill switch, tier limit, environment block, rollout, autonomy gate, and dry-run replay runs straight on Flagsmith.

## Quickstart (3 env vars)

You'll need Go 1.27+, Node.js 22+, Docker Compose, a Flagsmith project/environment, and a Google AI Studio key.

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

Build the React console and Go binary, provision Flagsmith and Postgres, and start the server:

```sh
npm --prefix web install && npm --prefix web run build
go build -o breaker ./cmd/breaker
./breaker verify-flagsmith && ./breaker setup
./breaker serve
```

Open `http://127.0.0.1:3001`. `./breaker setup` seeds 10 demo ops records and 6 historical runs (15 tool calls) in Postgres, and provisions the 8 flags and 4 segments in Flagsmith.

## Connecting external MCP clients & upstream servers

Point any Streamable HTTP MCP client at `http://127.0.0.1:3001/mcp`. Breaker maps `X-Trait-*` headers to Flagsmith traits (for example, `X-Trait-Account-Tier` becomes `account_tier`), alongside `X-Agent-Id` (`agent_id`) and `X-Env` (`env`). When querying the bundled store, resolved record attributes also supply `account_tier` and `env`.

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

To proxy your own stdio MCP server instead of the built-in ops store, set `UPSTREAM_CMD`:

```sh
UPSTREAM_CMD='python3 /path/to/mcp_server.py' ./breaker serve
```

## 2:30 demo walkthrough

1. **0:00-0:35 · Inspect & target the unguarded $400 call.** Open **`Inspect & Rules`**. Under **Recorded Agent Runs**, find the `$400` `transfer_funds` call on `REC-1001` (`finance-bot`, `standard`) and click **Target**. In **Rule Assistant**, enter *"Cap standard account transfers at $50, keep VIP accounts at $250"* (or click the quick prompt chip) and click **Preview Dry Run**.
2. **0:35-1:10 · Verify Dry Run Proof & push to Flagsmith.** **Dry Run Proof** reports **2 Blocked · 2 Cancelled follow-ups · 11 Preserved**. Toggle **Changed only** to show the two blocked standard transfers (`$400` and `$275`) and the two downstream `send_message` confirmations marked `CANCELLED_DOWNSTREAM`. Confirm all four **Zero-Collateral Safety Guard** checks pass (`No self-escalation`, `No safe-tool blocks`, `0 VIP regressions`, `Addresses target risk`). With `policy_auto_approve` OFF, click **Approve & Push to Flagsmith** to deploy the `standard_accounts` override and record it under **Active Deployments** with 1-click **Revert**.
3. **1:10-1:55 · Trip the live circuit mid-batch.** Switch to **`Live Circuit`** and place it side by side with the Flagsmith dashboard. Click **Run Live Batch** (4 tasks, 2.5s pacing). Task 1 (`finance-bot`, VIP `$180` on `REC-2001`) executes through the closed circuit; Task 2 (`finance-bot`, Standard `$400` on `REC-2002`) trips the policy cap and escalates back to the agent. Click **Pause** after Task 2, flip `tool_transfer_funds` OFF in Flagsmith, and watch the SVG breaker switch trip open while `transfer_funds` vanishes live from **AI Agent** via `tools/list_changed`.
4. **1:55-2:30 · Confirm kill-switch escalation & prod protection.** Click **Resume**. Task 3 (`finance-bot`, VIP `$90` on `REC-2003`) escalates cleanly because the global `tool_transfer_funds` kill switch is tripped. Task 4 (`infra-bot`, `SVC-2004` in `prod`) attempts `modify_infra`, hitting `policy_modify_infra` (`blocked_envs: ["prod"]`) so the production service stays protected.

**Autonomous mode:** Flip `policy_auto_approve` ON in Flagsmith when you want zero-collateral proposals (all 4 guard checks green) to auto-apply immediately without waiting on human click-through, while proposals with VIP regressions or safe-tool blocks are still held for **Override & Approve**.

## Project layout & tests

| Path | What lives there |
| --- | --- |
| `cmd/breaker` | CLI (`serve`, `store-mcp`, `setup`, `verify-flagsmith`) and HTTP server wiring |
| `internal/config` | Environment config loading and validation |
| `internal/mcp` | Streamable HTTP proxy, trait resolution, flag poller, and built-in stdio ops store |
| `internal/flagsmith` | Edge and Management API clients, offline SDK replay, policy parser, and Zero-Collateral Guard |
| `internal/copilot`, `internal/llm`, `internal/runner` | Natural-language rule drafting, Gemini client, and live multi-agent batch runner |
| `internal/api`, `internal/db`, `internal/seed` | Console REST/SSE API, Postgres repository and schema, and seeded demo records/runs |
| `web` | React + Vite Console (`Inspect & Rules` and `Live Circuit`) embedded in the Go binary |

With Postgres 16 running on port `5439`, run the full Go test suite with race detection:

```sh
go test -race ./...
```
