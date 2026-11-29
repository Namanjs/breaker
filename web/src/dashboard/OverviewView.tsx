import {
  Activity,
  Check,
  ChevronRight,
  ClipboardCheck,
  Radio,
  Shield,
  ShieldBan,
  Timer,
  ZapOff,
} from "lucide-react";
import { useState } from "react";
import { DashboardBand, decisions, FilterPills, formatToolName, iconProps, jsonText, Metric, policyCategory, relativeTime, SearchInput, StatusPill, type Tone, type ViewFilters } from "./layout";
import type { EnvironmentSummary, PolicyDeployment, PolicyReview, RunWithCalls, ToolCall, ToolDecision } from "./types";

type OverviewViewProps = {
  runs: RunWithCalls[];
  env: EnvironmentSummary;
  reviews: PolicyReview[];
  deployments: PolicyDeployment[];
  onSelectView: (view: "Policies" | "Reviews", filters?: ViewFilters) => void;
};

const timelineFilters = ["All", "Blocked", "Allowed"] as const;
const runFilters = ["All", "Prod", "Staging", "Blocked"] as const;
const isBlocked = (call: ToolCall) => call.decision !== "ALLOWED";
const decisionIcons = { ALLOWED: Check, BLOCKED_REMOTE_CONFIG: ShieldBan, BLOCKED_KILL_SWITCH: ZapOff, BLOCKED_RATE_LIMIT: Timer, BLOCKED_EVALUATION_ERROR: ShieldBan };

function callEnv(call: ToolCall, run: RunWithCalls): string {
  const traitEnv = call.resolved_traits_json?.env;
  if (typeof traitEnv === "string" && traitEnv.trim()) return traitEnv.trim();
  const argEnv = call.arguments_json?.env;
  if (typeof argEnv === "string" && argEnv.trim()) return argEnv.trim();
  return run.env || "—";
}

function runEnvs(run: RunWithCalls): string[] {
  const envs = [...new Set(run.calls.map((call) => callEnv(call, run)).filter((v) => v && v !== "—"))];
  return envs.length ? envs : (run.env ? [run.env] : []);
}

function formatRunID(id: string): string {
  if (id.length <= 24) return id;
  return `${id.slice(0, 12)}…${id.slice(-10)}`;
}

function summarizeRunActivity(run: RunWithCalls): string {
  if (run.request_message.trim()) return run.request_message;
  const sorted = [...run.calls].sort((a, b) => a.step_index - b.step_index);
  if (!sorted.length) return "No tool calls recorded";
  return sorted.map((call) => {
    const env = callEnv(call, run);
    const label = formatToolName(call.tool_name);
    return env && env !== "—" ? `${label} (${env})` : label;
  }).join(" → ");
}

function CallPill({ decision }: { decision: ToolDecision }) {
  return <StatusPill tone={decisions[decision].tone}>{decisions[decision].label}</StatusPill>;
}

function ToolCallBreakdown({ totals, callCount, revision }: {
  totals: Record<ToolDecision, number>;
  callCount: number;
  revision: string;
}) {
  const breakdown = (Object.keys(decisions) as ToolDecision[])
    .filter((decision) => decision !== "BLOCKED_EVALUATION_ERROR" || totals[decision] > 0)
    .map((decision) => ({
      ...decisions[decision],
      count: totals[decision],
      percent: callCount ? totals[decision] * 100 / callCount : 0,
    }));
  const allowed = Math.round(breakdown[0].percent);
  const blocked = callCount ? 100 - allowed : 0;
  let offset = 0;
  const arcs = [
    { label: "Allowed", count: totals.ALLOWED, color: "#22c55e" },
    { label: "Blocked", count: totals.BLOCKED_REMOTE_CONFIG + totals.BLOCKED_KILL_SWITCH + totals.BLOCKED_EVALUATION_ERROR, color: "#ef4444" },
    { label: "Rate Limited", count: totals.BLOCKED_RATE_LIMIT, color: "#f59e0b" },
  ].filter((entry) => entry.count > 0);
  const gap = arcs.length > 1 ? 0.8 : 0;

  return (
    <section className="flex h-full min-w-0 flex-col" aria-labelledby="tool-call-breakdown">
      <h2 id="tool-call-breakdown" className="text-[15px] font-medium tracking-[-0.01em] text-[#f5f5f5]">Tool Call Breakdown</h2>
      <div className="my-auto grid min-w-0 items-center gap-5 py-5 xl:grid-cols-[132px_minmax(0,1fr)]">
        <div className="relative mx-auto grid size-[132px] place-items-center">
          <svg width="132" height="132" viewBox="0 0 132 132" className="absolute inset-0" aria-hidden="true">
            <circle cx="66" cy="66" r="59" fill="none" stroke="#1f1f1f" strokeWidth="5" />
            {arcs.map((entry) => {
              const percent = callCount ? entry.count * 100 / callCount : 0;
              const start = offset;
              const dashLength = Math.max(percent - gap, 0.5);
              offset += percent;
              return (
                <circle key={entry.label} cx="66" cy="66" r="59" fill="none" stroke={entry.color} strokeWidth="5"
                  pathLength="100" strokeDasharray={`${dashLength} ${100 - dashLength}`} strokeDashoffset={-start}
                  transform="rotate(-90 66 66)" />
              );
            })}
          </svg>
          <div className="text-center tabular-nums">
            <div className="font-mono text-[26px] leading-none tracking-tight text-foreground">{allowed}%</div>
            <div className="mt-1 text-xs tracking-wider text-[#9ca3af]">ALLOWED</div>
            <div className="mt-1 text-xs text-[#737373]">{blocked}% blocked</div>
          </div>
        </div>
        <div className="grid min-w-0 gap-3.5">
          {breakdown.map((entry) => (
            <div className="grid min-w-0 gap-1.5" key={entry.breakdown}>
              <div className="flex min-w-0 items-center justify-between gap-2 text-[13px]">
                <span className="min-w-0 truncate text-[#b3b3b3]" title={entry.breakdown}>{entry.breakdown}</span>
                <span className="shrink-0 font-mono text-[#f2f2f2] tabular-nums">{entry.count}</span>
              </div>
              <div className="h-1 rounded-full bg-[#242424]" aria-hidden="true">
                <div className="h-full rounded-full transition-[width] duration-300 ease-out motion-reduce:transition-none" style={{ width: `${entry.percent}%`, backgroundColor: entry.color }} />
              </div>
            </div>
          ))}
        </div>
      </div>
      <div className="flex min-w-0 items-center justify-between gap-3 border-t border-[#242424] pt-3 text-[12px] text-[#9ca3af] tabular-nums">
        <span className="min-w-0 truncate" title={revision || undefined}>
          <span className="text-[#737373]">Revision</span>{" "}
          <span className="font-mono text-[#d4d4d4]">{revision ? revision.slice(0, 8) : "—"}</span>
        </span>
        <span className="shrink-0">{callCount} calls</span>
      </div>
    </section>
  );
}

function MatchedFlag({ name }: { name: string }) {
  return (
    <span className="min-w-0 max-w-full truncate rounded border border-[#242424] bg-[#111] px-1.5 py-0.5 font-mono text-[12px] text-[#a3a3a3]" title={name}>
      {name}
    </span>
  );
}

function RecentToolCalls({ latest }: { latest: { run: RunWithCalls; call: ToolCall }[] }) {
  const [filter, setFilter] = useState<(typeof timelineFilters)[number]>("All");
  const visible = latest.filter(({ call }) => filter === "All" || (filter === "Blocked" ? isBlocked(call) : !isBlocked(call)));

  return (
    <section className="min-w-0" aria-labelledby="recent-tool-calls">
      <div className="mb-2 flex min-w-0 flex-wrap items-center justify-between gap-2">
        <h2 id="recent-tool-calls" className="text-[15px] font-medium tracking-[-0.01em] text-[#f5f5f5]">Recent Tool Calls</h2>
        <FilterPills label="Filter timeline" options={timelineFilters} value={filter} onChange={setFilter} />
      </div>
      <div className="relative min-w-0">
        <ul key={filter} tabIndex={0} aria-label="Latest tool calls"
          className={`dashboard-list-reveal h-[344px] min-w-0 divide-y divide-[#242424] overflow-y-auto overscroll-contain ${visible.length > 4 ? "pb-8" : ""}`}>
          {visible.map(({ call, run }) => {
            const Icon = decisionIcons[call.decision];
            const envLabel = callEnv(call, run);
            return (
              <li key={call.id} className="flex min-w-0 items-center gap-3.5 py-3.5">
                <span className="grid size-7 shrink-0 place-items-center rounded-md border border-[#242424]" style={{ color: decisions[call.decision].color }}>
                  <Icon {...iconProps} size={14} />
                </span>
                <div className="min-w-0 flex-1">
                  <div className="flex min-w-0 items-center gap-2">
                    <span className="min-w-0 truncate text-[13.5px] font-medium text-[#f2f2f2]" title={call.tool_name}>{formatToolName(call.tool_name)}</span>
                    <span className="shrink-0 rounded-md border border-[#242424] px-1.5 py-0.5 font-sans text-[12px] font-medium text-[#9ca3af]">{envLabel}</span>
                  </div>
                  <div className="mt-1 flex min-w-0 items-center gap-2 text-[12px] text-[#8a8a8a]">
                    <span className="min-w-0 truncate" title={run.agent_id}>{run.agent_id}</span>
                    <time className="shrink-0 whitespace-nowrap" dateTime={call.created_at} title={call.created_at}>{relativeTime(call.created_at)}</time>
                    {call.matched_flag && <MatchedFlag name={call.matched_flag} />}
                  </div>
                </div>
                <CallPill decision={call.decision} />
              </li>
            );
          })}
          {!visible.length && <li className="py-5 text-sm text-[#9ca3af]">{!latest.length && filter === "All" ? "No tool calls recorded yet" : "No calls match this filter."}</li>}
        </ul>
        {visible.length > 4 && (
          <div aria-hidden="true" className="pointer-events-none absolute inset-x-0 bottom-0 h-8 bg-gradient-to-t from-breaker to-transparent" />
        )}
      </div>
    </section>
  );
}

function runStatus(run: RunWithCalls): { label: string; tone: Tone } {
  if (run.status === "error") return { label: "Error", tone: "red" };
  if (run.status === "stopped") return { label: "Stopped", tone: "amber" };
  if (run.status === "escalated") return { label: "Escalated", tone: "amber" };
  if (run.calls.some(isBlocked)) return { label: "Blocked", tone: "red" };
  if (run.status === "running") {
    const latestMs = Math.max(Date.parse(run.created_at) || 0, ...run.calls.map((c) => Date.parse(c.created_at) || 0));
    if (latestMs > 0 && Date.now() - latestMs < 30_000) return { label: "Live", tone: "sky" };
    return { label: "Allowed", tone: "emerald" };
  }
  return { label: run.status === "completed" ? "Completed" : run.status, tone: run.status === "completed" ? "emerald" : "neutral" };
}

const summaryDate = new Intl.DateTimeFormat("en-US", { month: "short", day: "numeric", timeZone: "UTC" });
const summaryNumber = new Intl.NumberFormat("en-US", { maximumFractionDigits: 20 });
const boilerplateFields = new Set(["env", "record_id", "task_id", "run_id"]);

function summarizeValue(value: unknown): string {
  if (value == null) return "";
  if (Array.isArray(value)) return `${value.length} ${value.length === 1 ? "item" : "items"}`;
  if (typeof value === "object") {
    const count = Object.keys(value).length;
    return `${count} ${count === 1 ? "field" : "fields"}`;
  }
  if (typeof value === "number") return summaryNumber.format(value);
  const label = String(value).trim().replace(/\s+/g, " ");
  if (/^\d{4}-\d{2}-\d{2}(?:T|$)/.test(label)) {
    const date = new Date(label);
    if (Number.isFinite(date.getTime())) return summaryDate.format(date);
  }
  if (label.length <= 100) return label;
  const excerpt = label.slice(0, 100);
  const lastSpace = excerpt.lastIndexOf(" ");
  return `${lastSpace >= 80 ? excerpt.slice(0, lastSpace) : excerpt}…`;
}

function summarizeCall(call: ToolCall): string {
  const args = call.arguments_json;
  const field = (key: string) => summarizeValue(args[key]);
  const join = (...parts: string[]) => parts.filter(Boolean).join(" — ");
  const qualified = (label: string, qualifier: string) => qualifier ? `${label} (${qualifier})` : label;
  const channel = field("channel");
  const message = field("message");
  const quotedMessage = message ? `“${message}”` : "";
  const amount = field("amount");
  const money = amount ? [amount, field("currency")].filter(Boolean).join(" ") : "";
  let summary = "";

  switch (call.tool_name) {
    case "purge_cache": {
      const cluster = field("cluster");
      const region = field("region");
      const count = Array.isArray(args.keys) ? args.keys.length : null;
      const target = cluster ? qualified(`Cluster ${cluster}`, region) : region ? `Region ${region}` : "";
      summary = join(target, count === null ? "" : `${count} cache ${count === 1 ? "key" : "keys"}`);
      break;
    }
    case "post_incident_update":
      summary = join(channel ? qualified(`Channel ${channel}`, field("visibility")) : field("visibility"), quotedMessage);
      break;
    case "send_confirmation": {
      const template = field("template");
      summary = join(channel && `Channel ${channel}`, template ? `template “${template}”` : quotedMessage);
      break;
    }
    case "transfer_funds": {
      const destination = field("destination") || field("beneficiary") || field("beneficiary_id") || field("destination_type").replaceAll("_", " ");
      summary = money ? `Amount ${money}${destination ? ` to ${destination}` : ""}` : destination && `Destination ${destination}`;
      break;
    }
    case "refund_order": {
      const order = field("order_id");
      summary = join(order && `Order ${order}`, money, field("reason"));
      break;
    }
    case "query_ledger": {
      const account = field("account_id");
      const start = field("period_start");
      const end = field("period_end");
      const period = start && end ? `${start} to ${end}` : start ? `From ${start}` : end ? `Through ${end}` : "";
      summary = join(account && `Account ${account}`, period);
      break;
    }
  }

  if (summary) return summary;
  const details = Object.entries(args)
    .filter(([key]) => !boilerplateFields.has(key))
    .flatMap(([key, value]) => {
      const detail = summarizeValue(value);
      return detail ? [`${key.replaceAll("_", " ")}: ${detail}`] : [];
    });
  return join(...details.slice(0, 3)) || "No arguments provided.";
}

function RunTraceStep({ call, run }: { call: ToolCall; run: RunWithCalls }) {
  const [showJSON, setShowJSON] = useState(false);
  const jsonID = `run-step-json-${call.id}`;
  const envLabel = callEnv(call, run);

  return (
    <li className="relative min-w-0 py-4">
      <span aria-hidden="true" className="absolute top-[23px] -left-6 size-2 rounded-full"
        style={{ backgroundColor: decisions[call.decision].color }} />
      <div className="flex min-w-0 flex-wrap items-start gap-x-3 gap-y-2">
        <div className="flex min-w-0 flex-1 basis-[12rem] flex-wrap items-center gap-x-2.5 gap-y-1">
          <span className="text-xs whitespace-nowrap text-[#737373]">Step {call.step_index}</span>
          <span className="min-w-0 text-[14px] font-medium break-words text-[#f5f5f5]" title={call.tool_name}>{formatToolName(call.tool_name)}</span>
          <span className="rounded border border-[#242424] px-1.5 py-0.5 text-xs text-[#9ca3af]">{envLabel}</span>
          <CallPill decision={call.decision} />
          {call.depends_on_step != null && (
            <span className="text-xs text-[#737373]">depends on step #{call.depends_on_step}</span>
          )}
        </div>
        <button type="button" aria-label={`Inspect JSON for step ${call.step_index}`} aria-expanded={showJSON}
          aria-controls={showJSON ? jsonID : undefined}
          className="ml-auto shrink-0 rounded-md border border-[#262626] bg-[#111] px-2.5 py-1 text-xs font-medium text-[#a3a3a3] hover:border-[#3f3f3f] hover:text-[#f2f2f2]"
          onClick={() => setShowJSON((current) => !current)}>
          Inspect JSON
        </button>
      </div>
      <p className="mt-1.5 text-[13px] leading-relaxed break-words text-[#a3a3a3]">{summarizeCall(call)}</p>
      {call.block_reason && (
        <div className="mt-3 rounded-r-md border-l-2 border-[#ef4444]/70 bg-[#ef4444]/[0.06] px-3.5 py-2.5 text-[13px] leading-relaxed break-words text-[#fca5a5]">
          {call.matched_flag && (
            <p className="mb-1 font-medium">Blocked by <code className="font-mono text-[12px] text-[#fecaca]">{call.matched_flag}</code></p>
          )}
          <p>{call.block_reason}</p>
        </div>
      )}
      {showJSON && (
        <pre id={jsonID} tabIndex={0} aria-label={`JSON for step ${call.step_index}`}
          className="mt-3 min-w-0 overflow-x-auto rounded-md border border-[#1f1f1f] bg-[#070707] p-3.5 font-mono text-[12px] leading-relaxed text-[#a3a3a3]">{jsonText({
            tool: call.tool_name,
            flag: call.matched_flag ?? null,
            arguments: call.arguments_json,
          })}</pre>
      )}
    </li>
  );
}

function RunTrace({ run, open, id }: { run: RunWithCalls; open: boolean; id: string }) {
  return (
    <div id={id} className="run-trace-reveal" data-open={open} aria-hidden={!open} inert={!open}>
      <div className="min-h-0 min-w-0 overflow-hidden">
        <div className="border-y border-[#242424] bg-[#0b0b0b] px-7 py-6">
          <div className="min-w-0">
            <div className="text-[12px] font-medium uppercase tracking-[0.06em] text-[#737373]">{run.request_message ? "Request" : "Run Activity"}</div>
            <p className="mt-1.5 max-w-4xl text-[14px] leading-relaxed break-words text-[#e5e5e5]">{summarizeRunActivity(run)}</p>
          </div>
          <ol className="mt-4 min-w-0 divide-y divide-[#1c1c1c] border-l border-[#242424] pl-5">
            {[...run.calls].sort((a, b) => a.step_index - b.step_index).map((call) => <RunTraceStep key={call.id} call={call} run={run} />)}
          </ol>
          {!run.calls.length && <p className="text-xs text-[#9ca3af]">No tool calls recorded for this run.</p>}
        </div>
      </div>
    </div>
  );
}

function RecentRuns({ runs }: { runs: RunWithCalls[] }) {
  const [query, setQuery] = useState("");
  const [filter, setFilter] = useState<(typeof runFilters)[number]>("All");
  const [expanded, setExpanded] = useState<Set<string>>(() => new Set());
  const term = query.trim().toLowerCase();
  const visible = runs.filter((run) => {
    const envs = runEnvs(run).map((e) => e.toLowerCase());
    const matchesFilter = filter === "All" || (filter === "Blocked" ? run.calls.some(isBlocked) : envs.includes(filter.toLowerCase()));
    return matchesFilter && (!term || [
      run.run_id, run.agent_id, ...envs, run.status, run.request_message,
      ...run.calls.flatMap((call) => [call.tool_name, formatToolName(call.tool_name), call.matched_flag, call.decision, call.block_reason, call.policy_revision]),
    ].some((value) => value?.toLowerCase().includes(term)));
  });

  function toggleRun(runID: string) {
    setExpanded((current) => {
      const next = new Set(current);
      if (next.has(runID)) next.delete(runID);
      else next.add(runID);
      return next;
    });
  }

  return (
    <section className="min-w-0 [overflow-anchor:none]" aria-labelledby="recent-runs">
      <div className="mb-4 flex min-w-0 flex-wrap items-center justify-between gap-3">
        <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1">
          <h2 id="recent-runs" className="text-[15px] font-medium tracking-[-0.01em] text-[#f5f5f5]">Recent Runs</h2>
          <span className="rounded-md border border-[#242424] bg-[#0d0d0d] px-1.5 py-0.5 text-xs text-[#8a8a8a] tabular-nums">{visible.length}</span>
        </div>
        <div className="flex min-w-0 flex-wrap items-center gap-3">
          <SearchInput label="Search runs" placeholder="Search run ID, tool, agent..." value={query} onChange={setQuery} />
          <FilterPills label="Filter runs" options={runFilters} value={filter} onChange={setFilter} />
        </div>
      </div>
      <div className="min-w-0" role="list" aria-labelledby="recent-runs">
        <div className="overflow-x-auto" aria-hidden="true">
          <div className="run-summary-grid run-summary-header">
            <span>Status</span><span>Run ID</span><span>Agent / envs</span><span>Activity</span>
            <span>Calls</span><span>Revision</span><span>Time</span><span />
          </div>
        </div>
        {visible.map((run) => {
          const status = runStatus(run);
          const revision = run.calls.at(-1)?.policy_revision;
          const open = expanded.has(run.run_id);
          const detailID = `run-details-${run.run_id}`;
          const envs = runEnvs(run).join(", ") || "—";
          const activity = summarizeRunActivity(run);
          return (
            <div key={run.run_id} role="listitem" className="run-list-item">
              <div className="overflow-x-auto">
                <button type="button" className="run-summary-grid run-summary-row hover:bg-white/[0.025]"
                  aria-label={`${open ? "Collapse" : "Expand"} run ${run.run_id}`} aria-expanded={open} aria-controls={detailID}
                  onClick={() => toggleRun(run.run_id)}>
                  <span><StatusPill tone={status.tone}>{status.label}</StatusPill></span>
                  <span className="block min-w-0 truncate font-mono text-[#d4d4d4]" title={run.run_id}>{formatRunID(run.run_id)}</span>
                  <span className="min-w-0"><span className="block truncate text-[#d4d4d4]" title={run.agent_id}>{run.agent_id}</span>
                    <span className="mt-0.5 block text-xs text-[#9ca3af]">{envs}</span></span>
                  <span className="block min-w-0 truncate text-[#a3a3a3]" title={activity}>{activity}</span>
                  <span className="text-[#d4d4d4] tabular-nums">{run.calls.length}</span>
                  <span className="block min-w-0 truncate font-mono text-[#9ca3af]" title={revision}>{revision || "—"}</span>
                  <time className="whitespace-nowrap text-[#9ca3af]" dateTime={run.created_at} title={run.created_at}>{relativeTime(run.created_at)}</time>
                  <span className="grid size-6 place-items-center rounded text-[#9ca3af]"><ChevronRight {...iconProps} size={14}
                    className={`transition-transform duration-200 motion-reduce:transition-none ${open ? "rotate-90" : ""}`} /></span>
                </button>
              </div>
              <RunTrace run={run} open={open} id={detailID} />
            </div>
          );
        })}
        {!visible.length && <p className="px-3.5 py-[15px] text-[13px] text-[#9ca3af]">{!runs.length && filter === "All" && !term ? "No agent runs recorded yet" : "No runs match this search and filter."}</p>}
      </div>
    </section>
  );
}

export function OverviewView({ runs, env, reviews, deployments, onSelectView }: OverviewViewProps) {
  const calls = runs.flatMap((run) => run.calls.map((call) => ({ run, call })))
    .sort((a, b) => b.call.created_at.localeCompare(a.call.created_at));
  const totals: Record<ToolDecision, number> = {
    ALLOWED: 0, BLOCKED_REMOTE_CONFIG: 0, BLOCKED_KILL_SWITCH: 0, BLOCKED_RATE_LIMIT: 0, BLOCKED_EVALUATION_ERROR: 0,
  };
  for (const { call } of calls) totals[call.decision]++;
  const envCount = new Set(calls.map(({ call, run }) => callEnv(call, run)).filter((v) => v && v !== "—")).size;
  const connectedTools = env.tools?.length ? new Set(env.tools.map((tool) => tool.name)) : null;
  const policies = Object.entries(env.flags).filter(([name]) =>
    policyCategory(name) === "policy" && (!connectedTools || connectedTools.has(name.slice(7))),
  );
  const revision = deployments.find((deployment) => deployment.status === "applied" && deployment.effective_policy_revision)?.effective_policy_revision
    ?? calls[0]?.call.policy_revision ?? "";

  return (
    <>
      <DashboardBand className="dashboard-tiles auto-rows-[minmax(128px,auto)]">
        <Metric icon={Activity} label="AGENT RUNS" value={runs.length} note={<StatusPill tone="neutral">{envCount} {envCount === 1 ? "env" : "envs"}</StatusPill>} />
        <Metric icon={Radio} label="ACTIVE POLICIES" value={<>{policies.filter(([, flag]) => flag.enabled).length}<span className="text-base text-[#9ca3af]"> / {policies.length}</span></>}
          note={<StatusPill tone="sky">Flagsmith</StatusPill>} />
        <Metric icon={ClipboardCheck} label="PENDING REVIEWS" value={reviews.filter((review) => review.status === "pending").length}
          note={<StatusPill tone="amber">2-person</StatusPill>} action={{ label: "Review", onClick: () => onSelectView("Reviews") }} />
        <Metric icon={Shield} label="BLOCKED CALLS" value={calls.length - totals.ALLOWED} note={<StatusPill tone="red">Enforced</StatusPill>} />
      </DashboardBand>
      <DashboardBand className="dashboard-split auto-rows-[minmax(280px,auto)]">
        <ToolCallBreakdown totals={totals} callCount={calls.length} revision={revision} />
        <RecentToolCalls latest={calls.slice(0, 14)} />
      </DashboardBand>
      <DashboardBand className="dashboard-band-flush min-h-[240px] flex-1">
        <RecentRuns runs={runs} />
      </DashboardBand>
    </>
  );
}
