# Breaker

**Live circuit breakers and dry-run rules for AI agents, powered by Flagsmith.**

## The problem & how Breaker works

A support agent sees a delayed order and calls `issue_refund` for $400. You've decided that Standard refunds over $50 need a human, but VIPs can still get up to $250 automatically. The cap has to hold even when the agent makes the call anyway.

Breaker sits between the agent and its MCP server. It checks each call against Flagsmith before forwarding it. In this example, the $400 refund never reaches the store, and the agent gets a tool error telling it to escalate. A $180 VIP refund still goes through.

You can draft that rule in plain English, then replay recorded calls before approving it. The replay also marks dependent follow-ups, such as a reply that would have told the customer their refund went through. If you need to stop refunds altogether, turn off `tool_issue_refund` in Flagsmith. Breaker blocks the call and removes it from the agent's tool list.

## Architecture

```mermaid
flowchart LR
    clients["MCP clients<br/>Cursor, Claude Code, built-in support agent"]
    subgraph breaker["Breaker Go binary"]
        proxy["MCP proxy<br/>Streamable HTTP"]
        console["Embedded React Console"]
        replay["Flagsmith Go SDK v5<br/>offline engine"]
    end
    pg["Postgres 16"]
    store["Upstream MCP store<br/>separate stdio process"]
    edge["Flagsmith Edge API"]
    management["Flagsmith Management API"]
    gemini["Gemini"]

    clients -->|tools/list and tools/call| proxy
    proxy -->|allowed calls over stdio| store
    proxy -->|identity checks and environment snapshots| edge
    proxy -->|call traces| pg
    store -->|orders and refunds| pg
    console -->|read traces and deployments| pg
    console -->|draft rule| gemini
    console -->|replay candidate rules| replay
    edge -->|environment document| replay
    console -->|approve or revert| management
```

## How Breaker uses Flagsmith (100% Free / OSS)

The demo uses the Flagsmith Cloud free plan and the open-source Go SDK. [Flagsmith pricing](https://www.flagsmith.com/pricing) · [Flagsmith open source](https://www.flagsmith.com/open-source)

| Flagsmith feature | What Breaker does with it |
| --- | --- |
| Feature flags | `tool_*` flags act as kill switches. When `tool_issue_refund` is off, Breaker hides `issue_refund` from tool discovery and rejects direct calls to it. |
| Segments + Remote Config JSON | `policy_issue_refund` supplies tier-specific limits and escalation messages. `agent_guardrails` supplies the per-run action budget. |
| Percentage rollout | `tool_cancel_order` is off by default and enabled for `rollout_20_pct`. Flagsmith assigns identities to the 20% cohort. |
| Official Flagsmith Go SDK v5, offline mode | **Dry Run** applies proposed operations to a copy of the live environment document and replays stored calls with their original traits. It marks dependent calls as cancelled when an earlier action would be blocked. |
| Management API | **Approve & Push to Flagsmith** writes through the v1 API, using versioned publishes where the environment supports them. **Revert** restores the saved pre-change flag state in one click. |

Breaker has no rules database of its own. Every kill switch, tier limit, rollout, and dry-run replay runs straight on Flagsmith. Postgres stores demo orders, traces, and deployment history, including the snapshot used to revert a change.

## Quickstart (3 env vars)

You'll need Go 1.27+, Node.js 22.12+, Docker Compose, a Flagsmith demo environment, and a Google AI Studio key.

```sh
docker compose up -d
cp .env.example .env
```

Postgres 16 listens on port `5439`. Breaker's built-in `DATABASE_URL` matches the Compose service. In `.env`, fill in these three values:

| Variable | Where to get it |
| --- | --- |
| `FLAGSMITH_SERVER_KEY` | The Flagsmith server-side SDK key for your demo environment, starting with `ser.`. |
| `FLAGSMITH_ORG_API_KEY` | An organization API key that can manage the demo project's flags and segments. |
| `GEMINI_API_KEY` | A Google AI Studio key. The default model is `gemini-3.5-flash-lite`. |

```sh
npm --prefix web install && npm --prefix web run build
go build -o breaker ./cmd/breaker
./breaker verify-flagsmith && ./breaker setup
./breaker serve
```

Open `http://127.0.0.1:3001`. Setup seeds ten demo orders and six historical traces, then configures the flags and segments in your Flagsmith environment.

## Connecting external MCP clients (Cursor / Claude / any stdio MCP server)

Point a Streamable HTTP client at `http://127.0.0.1:3001/mcp`. Breaker maps `X-Trait-*` headers to Flagsmith traits. For example, `X-Trait-Customer-Tier` becomes `customer_tier`. With the bundled store, the order record supplies the customer tier when Breaker can resolve the order ID.

In Cursor, add this to `.cursor/mcp.json`. [Cursor MCP docs](https://cursor.com/docs/mcp)

```json
{
  "mcpServers": {
    "breaker": {
      "url": "http://127.0.0.1:3001/mcp",
      "headers": {
        "X-Trait-Customer-Tier": "standard",
        "X-Agent-Id": "cursor-support"
      }
    }
  }
}
```

For Claude Code, register the same endpoint with the CLI. [Claude Code MCP docs](https://code.claude.com/docs/en/mcp)

```sh
claude mcp add --transport http breaker http://127.0.0.1:3001/mcp \
  --header 'X-Trait-Customer-Tier: standard'
```

To proxy a different stdio MCP server, start Breaker with the command you'd normally give your client. The HTTP endpoint stays the same.

```sh
UPSTREAM_CMD='python3 /path/to/mcp_server.py' ./breaker serve
```

## 2:30 demo walkthrough

1. **0:00–0:30 · Start with the $400 call.** In **Historical Trace**, find `issue_refund($400)` and click **Draft Rule from Call**. In **Rule Assistant**, enter “Cap standard customer refunds at $50, keep VIPs at $250” and click **Draft Rule**.
2. **0:30–1:00 · Read the Dry Run.** The 15 recorded calls come back as **2 blocked, 2 cancelled follow-ups, 11 preserved**. In **Changed only**, point out the blocked refunds and the replies that depended on them.
3. **1:00–1:25 · Apply the rule.** Click **Approve & Push to Flagsmith**. Show the $50 override for `standard_customers` and the **Applied** entry under **Recent Deployments**.
4. **1:25–2:30 · Flip the switch while the agent is working.** Put **Live Queue** and the Flagsmith dashboard side by side. Select the **4s** delay and click **Run Live Batch**. Show the $180 VIP refund go through and the $400 Standard refund escalate. After the second ticket, click **Pause**, flip `tool_issue_refund` off in Flagsmith, and wait for `issue_refund` to disappear from **Live Agent Toolset**. Click **Resume** to show the $90 VIP request escalate with the switch off and the fourth ticket still get its delivery status.

## Project layout & tests

| Path | What lives there |
| --- | --- |
| `cmd/breaker` | CLI, HTTP server and the stdio store entry point |
| `internal/mcp` | Proxy, trait resolution, flag polling and upstream store |
| `internal/flagsmith` | Edge and Management clients, offline replay and policy checks |
| `internal/copilot`, `internal/llm`, `internal/runner` | Rule drafting, Gemini transport and live support tickets |
| `internal/api`, `internal/db`, `internal/seed` | Console API and events, Postgres persistence and demo data |
| `web` | React Console embedded in the Go binary |

With the Compose database running, the test suite also exercises Postgres-backed API and runner paths. Provider tests use local HTTP fixtures.

```sh
go test -race ./...
```
