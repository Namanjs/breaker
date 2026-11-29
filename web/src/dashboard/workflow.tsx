import { Check, ChevronRight, Copy } from "lucide-react";
import type { ReactNode } from "react";
import { useEffect, useId, useMemo, useRef, useState } from "react";
import { decisions, FilterPills, formatFlagTitle, formatToolName, jsonText, policyCategory, StatusPill, summarizePolicyRule } from "./layout";
import type { DryRunReport, PolicyOp, ToolDecision } from "./types";

export const baseAction = "inline-flex min-h-8 items-center justify-center rounded-md border px-3 py-1.5 text-xs font-medium transition-colors duration-150 disabled:cursor-not-allowed disabled:opacity-40 motion-reduce:transition-none";
export const darkAction = baseAction + " border-[#2a2a2a] bg-[#121212] text-[#e5e5e5] hover:border-[#4a4a4a] hover:bg-[#1a1a1a] hover:text-white";
export const primaryAction = baseAction + " border-[#f2f2f2] bg-[#f2f2f2] text-[#070707] hover:border-white hover:bg-white";
export const sectionTitle = "text-[15px] font-medium tracking-[-0.01em] text-[#f5f5f5]";
export const queuePane = "min-w-0 space-y-4 lg:sticky lg:top-6 lg:max-h-[calc(100dvh-112px)] lg:overflow-y-auto";
export const detailPane = "min-w-0 space-y-6 lg:max-h-[calc(100dvh-112px)] lg:overflow-y-auto";

const jsonTokenPattern = /("(?:\\.|[^"\\])*"\s*:)|("(?:\\.|[^"\\])*")|(\b-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?\b)|(\b(?:true|false|null)\b)|([{}[\],:])/g;

function highlightJson(source: string): ReactNode[] {
  const nodes: ReactNode[] = [];
  let cursor = 0;
  let index = 0;
  for (const match of source.matchAll(jsonTokenPattern)) {
    const start = match.index ?? 0;
    if (start > cursor) nodes.push(source.slice(cursor, start));
    const [full, keyColon, str, num, keyword, punct] = match;
    if (keyColon) {
      const colonAt = keyColon.lastIndexOf(":");
      nodes.push(<span key={index++} className="text-[#93c5fd]">{keyColon.slice(0, colonAt)}</span>);
      nodes.push(<span key={index++} className="text-[#6b7280]">{keyColon.slice(colonAt)}</span>);
    } else if (str) {
      nodes.push(<span key={index++} className="text-[#86efac]">{str}</span>);
    } else if (num) {
      nodes.push(<span key={index++} className="text-[#fcd34d]">{num}</span>);
    } else if (keyword) {
      nodes.push(<span key={index++} className="text-[#38bdf8]">{keyword}</span>);
    } else if (punct) {
      nodes.push(<span key={index++} className="text-[#6b7280]">{punct}</span>);
    } else {
      nodes.push(full);
    }
    cursor = start + full.length;
  }
  if (cursor < source.length) nodes.push(source.slice(cursor));
  return nodes;
}

export function JsonDisclosure({ value, label = "Inspect JSON" }: { value: unknown; label?: string }) {
  const [open, setOpen] = useState(false);
  const panelID = useId();
  const [copied, setCopied] = useState(false);
  const copyTimer = useRef<number | null>(null);
  const formatted = useMemo(() => jsonText(value), [value]);
  const lineCount = useMemo(() => formatted.split("\n").length, [formatted]);
  const highlighted = useMemo(() => highlightJson(formatted), [formatted]);

  useEffect(() => () => {
    if (copyTimer.current !== null) window.clearTimeout(copyTimer.current);
  }, []);

  async function copyJson() {
    try {
      await navigator.clipboard?.writeText(formatted);
      setCopied(true);
      if (copyTimer.current !== null) window.clearTimeout(copyTimer.current);
      copyTimer.current = window.setTimeout(() => setCopied(false), 1800);
    } catch {
      setCopied(false);
    }
  }

  return (
    <div className="json-disclosure min-w-0 w-full">
      <button type="button" aria-expanded={open} aria-controls={panelID} onClick={() => setOpen((current) => !current)}
        className="flex w-full cursor-pointer items-center justify-between gap-3 rounded-md py-2 text-left text-[13px] font-medium text-[#9ca3af] transition-colors duration-150 hover:bg-white/[0.03] hover:text-[#f2f2f2] focus-visible:outline-1 focus-visible:outline-[#ddd] focus-visible:outline-offset-2 motion-reduce:transition-none">
        <span className="flex min-w-0 items-center gap-2">
          <ChevronRight
            size={14}
            strokeWidth={1.75}
            aria-hidden="true"
            className={`shrink-0 transition-transform duration-200 ease-out motion-reduce:transition-none ${open ? "rotate-90 text-[#e5e5e5]" : "text-[#737373]"}`}
          />
          <span className="truncate">{label}</span>
        </span>
        <span aria-hidden="true" className={`shrink-0 rounded border border-[#242424] bg-[#0d0d0d] px-1.5 py-0.5 font-mono text-[11px] font-normal text-[#737373] transition-opacity duration-150 motion-reduce:transition-none ${open ? "opacity-0" : "opacity-100"}`}>
          {lineCount} lines
        </span>
      </button>
      <div id={panelID} className="json-disclosure-panel" data-open={open} aria-hidden={!open} inert={!open}>
        <div className="min-h-0 min-w-0 overflow-hidden">
      <div className="mt-2.5 w-full min-w-0 overflow-hidden rounded-md border border-[#242424] bg-[#070707]">
        <div className="flex items-center justify-between gap-2 border-b border-[#1c1c1c] bg-[#0b0b0b] px-3.5 py-2">
          <span className="font-mono text-[11px] tracking-wide text-[#737373]">JSON · {lineCount} lines</span>
          <button
            type="button"
            onClick={() => void copyJson()}
            className="inline-flex items-center gap-1.5 rounded border border-[#2a2a2a] bg-[#111] px-2 py-1 text-[11.5px] font-medium text-[#d4d4d4] transition-colors duration-150 hover:border-[#444] hover:bg-[#181818] hover:text-white focus-visible:outline-offset-2"
          >
            {copied ? <Check size={12} strokeWidth={2} className="text-[#22c55e]" aria-hidden="true" /> : <Copy size={12} strokeWidth={1.75} className="text-[#9ca3af]" aria-hidden="true" />}
            <span>{copied ? "Copied" : "Copy"}</span>
          </button>
        </div>
        <pre
          tabIndex={0}
          className="max-h-80 w-full min-w-0 overflow-y-auto whitespace-pre-wrap break-words p-3.5 font-mono text-[12px] leading-[1.6] text-[#a3a3a3]"
        >
          <code>{highlighted}</code>
        </pre>
      </div>
        </div>
      </div>
    </div>
  );
}

export function OpCard({ op, controls }: { op: PolicyOp; controls?: ReactNode }) {
  const lines = op.type === "remove_segment_override"
    ? ["Remove this segment override and use the environment default."]
    : summarizePolicyRule(op.feature_name, { enabled: op.enabled, value: op.remote_config, string_value: "" }, policyCategory(op.feature_name));
  return <article className="min-w-0 space-y-3 rounded-md border border-[#242424] bg-[#0b0b0b] p-4">
    <div className="flex min-w-0 flex-wrap items-start justify-between gap-2">
      <div className="min-w-0">
        <h3 className="text-[14px] font-medium text-[#f2f2f2]">{formatFlagTitle(op.feature_name)}</h3>
        <p title={op.feature_name} className="mt-1 truncate font-mono text-xs text-[#737373]">{op.feature_name}</p>
      </div>
      <StatusPill tone={op.enabled ? "emerald" : "neutral"}>{op.enabled ? "Enabled" : "Disabled"}</StatusPill>
    </div>
    <p className="text-xs text-[#8a8a8a]">{op.segment_name ? `Segment ${op.segment_name}` : "Environment default"}</p>
    <div className="space-y-1 text-[13px] leading-relaxed text-[#b3b3b3]">{lines.map((line) => <p key={line}>{line}</p>)}</div>
    {controls}
    <JsonDisclosure value={op} />
  </article>;
}

export function ImpactStats({ report }: { report: DryRunReport }) {
  const metrics = [
    { label: "Newly Blocked", value: report.blocked_count, color: report.blocked_count ? "#ef4444" : "#9ca3af" },
    { label: "Cancelled Follow-ups", value: report.cancelled_followups_count, color: report.cancelled_followups_count ? "#f59e0b" : "#9ca3af" },
    { label: "Unknown After Block", value: report.unknown_followups_count, color: "#f59e0b" },
    { label: "Preserved Safe", value: report.preserved_count, color: "#22c55e" },
    { label: "Still Blocked", value: report.still_blocked_count, color: "#9ca3af" },
    { label: "Unblocked", value: report.unblocked_count, color: "#22c55e" },
  ];
  return <div className="grid min-w-0 grid-cols-1 gap-3 sm:grid-cols-3">{metrics.map((metric) =>
    <div key={metric.label} className="min-w-0 rounded-md border border-[#242424] bg-[#0b0b0b] p-3.5">
      <p className="text-xs text-[#8a8a8a]">{metric.label}</p>
      <p className="mt-2 font-mono text-2xl tabular-nums" style={{ color: metric.color }}>{metric.value}</p>
    </div>)}</div>;
}

export function DecisionPill({ decision }: { decision?: ToolDecision }) {
  if (!decision) return <StatusPill tone="neutral">Unknown</StatusPill>;
  return <StatusPill tone={decisions[decision].tone}>{decisions[decision].label}</StatusPill>;
}

export function ReplayList({ report, fade = false }: { report: DryRunReport; fade?: boolean }) {
  const [filter, setFilter] = useState<"Changed" | "All" | "Preserved">("Changed");
  const isChanged = (item: DryRunReport["items"][number]) => ["blocked", "cancelled_followup", "unknown_followup", "unblocked"].includes(item.outcome);
  const changedCount = report.items.filter(isChanged).length;
  const counts = { Changed: changedCount, All: report.items.length, Preserved: report.items.filter((item) => item.outcome === "preserved").length };
  const visible = report.items.filter((item) => filter === "All" || (filter === "Changed" ? isChanged(item) : item.outcome === "preserved"))
    .sort((a, b) => Number(isChanged(b)) - Number(isChanged(a)));
  const changeLabels = {
    blocked: { label: "Newly Blocked", tone: "red" },
    cancelled_followup: { label: "Cancelled", tone: "amber" },
    unknown_followup: { label: "Uncertain", tone: "amber" },
    unblocked: { label: "Unblocked", tone: "emerald" },
    preserved: { label: "Unchanged", tone: "neutral" },
    still_blocked: { label: "Unchanged", tone: "neutral" },
  } as const;

  return <div className="min-w-0 space-y-3">
    <FilterPills label="Filter replay" options={["Changed", "All", "Preserved"] as const} value={filter} onChange={setFilter} counts={counts} />
    <div className="relative min-w-0">
      <ul key={filter} tabIndex={0} aria-label="Replay steps" className={`dashboard-list-reveal max-h-[420px] min-w-0 divide-y divide-[#242424] overflow-y-auto ${fade && visible.length > 3 ? "pb-8" : ""}`}>
        {visible.map((item) => <li key={item.call_id} className="min-w-0 space-y-2 py-3.5">
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <h4 className="text-[13px] font-medium text-[#e5e5e5]">{formatToolName(item.tool_name)}</h4>
            <span className="rounded border border-[#242424] px-1.5 py-0.5 text-xs text-[#8a8a8a]">{item.env}</span>
            <span className="ml-auto"><StatusPill tone={changeLabels[item.outcome].tone}>{changeLabels[item.outcome].label}</StatusPill></span>
          </div>
          <p className="text-[12px] break-words text-[#737373]">{item.agent_id} · Step {item.step_index}</p>
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <DecisionPill decision={item.before_decision} /><span className="text-[#737373]" aria-label="becomes">→</span>
            {item.outcome === "cancelled_followup" ? <StatusPill tone="amber">Cancelled</StatusPill>
              : item.outcome === "unknown_followup" ? <StatusPill tone="amber">Uncertain</StatusPill>
              : <DecisionPill decision={item.after_decision} />}
          </div>
          <div className="space-y-1 text-xs text-[#8a8a8a]">
            <p>Policy decision <span className="text-[#d4d4d4]">{item.policy_decision}</span></p>
            <p>Workflow <span className="text-[#d4d4d4]">{item.workflow_prediction}</span></p>
          </div>
          {item.reason && <p className="text-[13px] leading-relaxed break-words text-[#9ca3af]">{item.reason}</p>}
        </li>)}
        {!visible.length && <li className="space-y-3 py-5 text-[13px] text-[#8a8a8a]">
          <p>{filter === "Changed" && changedCount === 0 ? "No recorded calls would change with this rule" : "No replay steps match this filter."}</p>
          {filter === "Changed" && changedCount === 0 && <button type="button" className="text-[13px] text-[#d4d4d4] underline underline-offset-4 hover:text-white" onClick={() => setFilter("All")}>Show all {report.items.length} calls</button>}
        </li>}
      </ul>
      {fade && visible.length > 3 && <div aria-hidden="true" className="pointer-events-none absolute inset-x-0 bottom-0 h-8 bg-gradient-to-t from-breaker to-transparent" />}
    </div>
  </div>;
}
