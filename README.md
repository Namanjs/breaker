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
        console["Embedded 3-Mode Console<br/>Inspect + Live + Experiments"]
        engine["Flagsmith Go SDK v5 Offline Engine<br/>+ Zero-Collateral Guard"]
        experiment["Policy Experiments<br/>Synthetic traffic runner"]
    end
    pg["Postgres 16"]
    upstream["Upstream MCP Server<br/>(stdio)"]
    edge["Flagsmith Edge API"]
    mgmt["Flagsmith Management API<br/>(v1 / v2 publishes)"]
    gemini["Gemini"]

    clients -->|tools/list & tools/call| proxy
    proxy -->|allowed calls over stdio| upstream
    proxy -->|live flag and multivariate cohort evaluation| edge
    proxy -->|runs & call traces| pg
    upstream -->|ops records & state| pg
    console -->|traces, deployments & experiment outcome metrics| pg
    console -->|run 42 synthetic identities| experiment
    experiment -->|read, transfer & notify via /mcp| proxy
    console -->|draft policy ops| gemini
    console -->|offline replay & guard checks| engine
    edge -->|environment document| engine
    console -->|approve, promote or revert| mgmt
```

## How Breaker uses Flagsmith (100% Free / OSS)

Breaker provisions 9 flags and 4 segments on the Flagsmith Cloud free plan and uses the open-source Flagsmith Go SDK v5. [Flagsmith pricing](https://www.flagsmith.com/pricing) · [Flagsmith open source](https://www.flagsmith.com/open-source)

| Flagsmith feature | What Breaker does with it |
| --- | --- |
| Per-tool kill switches (`tool_read_data`, `tool_transfer_funds`, `tool_modify_infra`, `tool_send_message`) | Turning any `tool_*` flag OFF hides that tool from `tools/list`, broadcasts `tools/list_changed` to connected agents, and rejects direct calls with a circuit-tripped error. |
| Segmented Remote Config policies (`policy_transfer_funds`, `policy_modify_infra`, `agent_guardrails`) | `policy_transfer_funds` enforces `max_amount` across `vip_accounts` ($250 override) and `standard_accounts` ($500 baseline until capped). `policy_modify_infra` enforces `blocked_envs: ["prod"]` alongside the `prod_env` segment. `agent_guardrails` enforces `max_actions_per_run`. |
| Percentage rollout (`rollout_20_pct`) | `tool_modify_infra` is OFF by default and enabled for the `rollout_20_pct` segment, letting Flagsmith assign identities to the 20% cohort. |
| Operator-managed autonomy gate (`policy_auto_approve`) | Defaults to OFF (human approval required) and cannot be modified by AI proposals. When ON, Breaker auto-applies a drafted change only if all 4 deterministic Zero-Collateral Safety Guard checks pass on the offline Dry Run (`no_self_escalation`, `no_safe_tool_blocks`, `no_vip_regressions`, `addresses_target_risk`). |
| Multivariate experiments (`experiment_transfer_policy`) | Flagsmith Edge assigns synthetic cohort identities to Control ($500), Strict ($50), or Balanced ($150 and 3 actions per run), with a 34% / 33% / 33% split. Breaker records per-call outcomes in Postgres and aggregates them on demand for the console. [Flagsmith multivariate flags](https://docs.flagsmith.com/managing-flags/core-management#multivariate-flags-abn) |
| Official Flagsmith Go SDK v5, offline mode | **Dry Run** clones the live environment document, applies candidate operations in memory, and replays stored calls with their original traits, marking dependent follow-ups as `CANCELLED_DOWNSTREAM`. |
| Management API (v1/v2 versioned publishes) | **Approve & Push to Flagsmith** writes changes through v1 feature-state endpoints or versioned feature publishes, depending on the environment. **Promote Winner** pushes the selected policy and turns the experiment off. **Revert** restores the saved pre-change flag states in one click. Promotion and revert publish each affected flag separately and wait for Edge to reflect the full result. [Flagsmith Management API](https://docs.flagsmith.com/integrating-with-flagsmith/flagsmith-api-overview/management-api) |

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

Open `http://127.0.0.1:3001`. `./breaker setup` seeds 10 demo ops records and 6 historical runs (15 tool calls) in Postgres, and provisions the 9 flags and 4 segments in Flagsmith.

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

## 3:00 demo walkthrough

1. **0:00-0:30 · Compare, promote, and revert.** Start on **Experiments** with the demo at baseline. The offline replay shows that Strict and Balanced both prevent $675 across six historical runs and 15 calls, with zero VIP regressions. Click **Run Synthetic Experiment Traffic** to run 42 accounts (36 Standard and six VIP). In our verified Flagsmith Cloud run, each variant gets 14 runs: Balanced completes 10 of 14 tasks (71.4%), blocks $1,600, and wins with zero false positives (a new Flagsmith project hashes to its own deterministic split). All six $180 VIP transfers succeed across the three variants. Click **Promote Winner** and wait for **Promoted to Flagsmith · Synced**. This sets the Standard cap to $150 and the action cap to three per run, then turns the experiment off. Click **Revert** to restore the $500 default, six actions per run, and the active 34% / 33% / 33% split.
2. **0:30-1:05 · Target the unguarded $400 call.** In **Inspect**, find the $400 `transfer_funds` call on `REC-1001` and click **Target** (or **Write a rule for this**). Use the quick prompt "Cap standard account transfers at $50, keep VIP accounts at $250" and click **Preview Dry Run**.
3. **1:05-1:40 · Review the proof and publish.** The Dry Run reports **2 blocked · 2 follow-ups cancelled · 11 unchanged**. Use **Changed only** to show the $400 and $275 transfers and the two confirmations marked cancelled. Check that all four safety checks pass. With `policy_auto_approve` OFF, click **Approve & Push to Flagsmith** and show the change under **Active deployments**.
4. **1:40-2:25 · Trip the circuit mid-batch.** Open **Live** beside the Flagsmith dashboard and click **Run Live Batch**. Task 1 allows the $180 VIP transfer. Task 2 blocks the $400 Standard transfer under the new cap. Pause after Task 2 and switch `tool_transfer_funds` OFF in Flagsmith. The circuit opens and the agent loses `transfer_funds` via `tools/list_changed`.
5. **2:25-3:00 · Resume and check the remaining decisions.** Task 3 escalates the $90 VIP transfer because the global kill switch is OFF. Task 4 attempts `modify_infra` in production and hits the infrastructure policy.

**Autonomous mode:** Flip `policy_auto_approve` ON in Flagsmith when you want zero-collateral proposals (all 4 guard checks green) to auto-apply immediately without waiting on human click-through, while proposals with VIP regressions or safe-tool blocks are still held for **Override & Approve**.

## Console & landing page

Breaker ships with a redesigned 3-view console (**Inspect**, **Live**, **Experiments**) built into the Go binary (`web/`) and a standalone static landing page in `site/` ready for Vercel or GitHub Pages. See [DESIGN.md](DESIGN.md) for the shared tokens, typography, and "colour means state" system.

![Inspect view showing Dry Run Proof](site/public/shots/inspect-dry-run.png)

![Live view showing the circuit breaker tripped open](site/public/shots/live-circuit.png)

![Experiments view showing Balanced winning across 42 synthetic identities](site/public/shots/experiments-results.png)

To build the static landing page:

```sh
npm --prefix site install && npm --prefix site run build
```

Update `site/src/config.ts` with your repository and demo video URL before deploying `site/dist`.

## Project layout & tests

| Path | What lives there |
| --- | --- |
| `cmd/breaker` | CLI (`serve`, `store-mcp`, `setup`, `verify-flagsmith`) and HTTP server wiring |
| `internal/config` | Environment config loading and validation |
| `internal/mcp` | Streamable HTTP proxy, trait resolution, flag poller, and built-in stdio ops store |
| `internal/flagsmith` | Edge and Management API clients, offline SDK replay, policy parser, and Zero-Collateral Guard |
| `internal/copilot`, `internal/llm`, `internal/runner` | Natural-language rule drafting, Gemini client, and live multi-agent batch runner |
| `internal/api`, `internal/db`, `internal/seed` | Console REST/SSE API, Postgres repository and schema, and seeded demo records/runs |
| `internal/experiments` | Synthetic MCP traffic runner and per-variant outcome metrics |
| `web` | React + Vite console with Inspect, Live, and Experiments, embedded in the Go binary |
| `site` | Standalone static landing page (`site/dist`) with animated circuit hero and real console screenshots |
| `DESIGN.md` | Shared graphite/state design system, typography scale, and component rules |

With Postgres 16 running on port `5439`, run the full Go test suite with race detection:

```sh
go test -race ./...
```
