import { ArrowUpRight, Search, X, type LucideIcon } from "lucide-react";
import { Children, useRef, type ReactNode } from "react";
import type { EnvironmentSummary, FeatureOverride, FlagEval, ToolDecision } from "./types";

export function connectedFlags(env: EnvironmentSummary): [string, FlagEval][] {
  const entries = Object.entries(env.flags);
  if (!env.tools?.length) return entries;
  const tools = new Set(env.tools.map((tool) => tool.name));
  return entries.filter(([name]) =>
    (name.startsWith("policy_") && name !== "policy_auto_approve" && tools.has(name.slice(7))) ||
    (name.startsWith("tool_") && tools.has(name.slice(5))),
  );
}

export function connectedOverrides(env: EnvironmentSummary): FeatureOverride[] {
  const allowed = new Set(connectedFlags(env).map(([name]) => name));
  return env.overrides.filter((override) => allowed.has(override.feature_name));
}

export function friendlyError(reason: unknown, fallback: string): string {
  const raw = reason instanceof Error ? reason.message : typeof reason === "string" ? reason : "";
  const lower = raw.toLowerCase();
  if (!raw.trim()) return fallback;
  if (lower.includes("requires a non-negative max_amount") || lower.includes("fallback_message")) {
    return "Add at least one condition (blocked environment, amount limit, or argument rule) and an escalation message to preview this policy.";
  }
  if (lower.includes("review_drifted") || lower.includes("changed since review") || lower.includes("drifted")) {
    return "Flagsmith policy state or recent traces changed since this review was created. Refresh and approve the updated review.";
  }
  if (lower.includes("own review") || lower.includes("self-approval") || lower.includes("different operator")) {
    return "A second operator must approve this review. Switch to an approver token in the bottom-left access menu.";
  }
  if (lower.includes("operator role") || lower.includes("forbidden")) {
    return "Your current operator token does not have permission for this action.";
  }
  if (lower.includes("operator authentication") || lower.includes("unauthorized")) {
    return "Operator authentication is required. Configure a valid bearer token in the bottom-left access menu.";
  }
  if (lower.includes("failed to fetch") || lower.includes("networkerror") || lower.includes("unavailable")) {
    return "Unable to reach the Breaker backend right now. Verify the server is running and try again.";
  }
  if (lower.includes("operation ") || lower.includes("json") || lower.includes("unexpected token") || lower.includes("request failed (")) {
    return fallback;
  }
  return raw;
}

export const toneClasses = {
  emerald: "border-[#22c55e]/20 bg-[#22c55e]/8 text-[#22c55e]",
  amber: "border-[#f59e0b]/20 bg-[#f59e0b]/8 text-[#f59e0b]",
  sky: "border-[#38bdf8]/20 bg-[#38bdf8]/8 text-[#38bdf8]",
  red: "border-[#ef4444]/20 bg-[#ef4444]/8 text-[#ef4444]",
  neutral: "border-[#242424] bg-[#0d0d0d] text-[#9ca3af]",
};

export type Tone = keyof typeof toneClasses;

export const decisions: Record<ToolDecision, { label: string; breakdown: string; tone: Tone; color: string }> = {
  ALLOWED: { label: "Allowed", breakdown: "Allowed", tone: "emerald", color: "#22c55e" },
  BLOCKED_REMOTE_CONFIG: { label: "Blocked", breakdown: "Blocked (Policy)", tone: "red", color: "#ef4444" },
  BLOCKED_KILL_SWITCH: { label: "Kill switch", breakdown: "Blocked (Kill Switch)", tone: "red", color: "#ef4444" },
  BLOCKED_EVALUATION_ERROR: { label: "Evaluation error", breakdown: "Evaluation Errors", tone: "red", color: "#ef4444" },
  BLOCKED_RATE_LIMIT: { label: "Rate limited", breakdown: "Rate Limited", tone: "amber", color: "#f59e0b" },
};

export const iconProps = { size: 16, strokeWidth: 1.75, "aria-hidden": true } as const;

export function Crosshair({ className }: { className: string }) {
  return <span className={`dashboard-joint ${className}`} aria-hidden="true" />;
}

export function DashboardBand({ className = "", children }: { className?: string; children: ReactNode }) {
  return (
    <div className={`dashboard-band ${className}`}>
      {Children.map(children, (cell, index) => (
        <div className="dashboard-cell relative min-w-0 bg-breaker px-5 py-5 sm:px-7 sm:py-6">
          {cell}
          {index > 0 && (
            <>
              <Crosshair className="dashboard-joint-column dashboard-joint-top" />
              <Crosshair className="dashboard-joint-column dashboard-joint-bottom" />
            </>
          )}
        </div>
      ))}
      <Crosshair className="dashboard-joint-bottom hidden lg:block" />
    </div>
  );
}

export function StatusPill({ tone, children }: { tone: Tone; children: ReactNode }) {
  return (
    <span className={`inline-flex max-w-full items-center gap-1.5 rounded-full border px-2.5 py-0.5 font-sans text-[12px] leading-4 font-medium whitespace-nowrap ${toneClasses[tone]}`}>
      <span className="size-1.5 shrink-0 rounded-full bg-current" aria-hidden="true" />
      {children}
    </span>
  );
}

export function Metric({ icon: Icon, label, value, note, action }: {
  icon: LucideIcon;
  label: string;
  value: ReactNode;
  note: ReactNode;
  action?: { label: string; onClick: () => void };
}) {
  return (
    <div className="flex min-w-0 flex-col gap-4 bg-breaker">
      <div className="flex min-w-0 items-center justify-between gap-2 font-sans text-xs font-medium tracking-[0.04em] text-[#9ca3af]">
        <span className="flex min-w-0 items-center gap-2">
          <Icon {...iconProps} className="shrink-0" />
          <span className="min-w-0 truncate" title={label}>{label}</span>
        </span>
        {action && (
          <button type="button" onClick={action.onClick} aria-label={`${action.label} ${label.toLowerCase()}`}
            className="inline-flex shrink-0 items-center gap-0.5 text-xs tracking-normal text-[#737373] transition-colors hover:text-[#f2f2f2] motion-reduce:transition-none">
            {action.label}
            <ArrowUpRight {...iconProps} size={12} />
          </button>
        )}
      </div>
      <span className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-2 gap-y-1">
        <span className="font-mono text-2xl leading-none font-medium text-foreground tabular-nums sm:text-[30px]">{value}</span>
        {note}
      </span>
    </div>
  );
}

export function SearchInput({ label, placeholder, value, onChange }: {
  label: string;
  placeholder: string;
  value: string;
  onChange: (value: string) => void;
}) {
  const input = useRef<HTMLInputElement>(null);

  return (
    <div className="relative min-w-0">
      <label className="flex min-w-0 items-center gap-2 rounded-md border border-[#242424] bg-[#0d0d0d] px-2.5 py-1.5 pr-8 text-[#8a8a8a] transition-colors focus-within:border-[#4a4a4a] focus-within:bg-[#111] focus-within:text-[#d4d4d4] motion-reduce:transition-none">
        <Search {...iconProps} size={14} className="shrink-0" />
        <input ref={input} type="text" role="searchbox" aria-label={label} placeholder={placeholder}
          value={value} onChange={(event) => onChange(event.target.value)}
          className="w-48 min-w-0 max-w-full bg-transparent text-xs text-foreground outline-none placeholder:text-[#8a8a8a] focus:outline-none focus-visible:outline-none" />
      </label>
      {value.length > 0 && (
        <button type="button" aria-label="Clear search"
          className="absolute inset-y-0 right-2 my-auto grid size-5 place-items-center rounded-sm text-[#737373] hover:text-[#e5e5e5]"
          onClick={() => { onChange(""); input.current?.focus(); }}>
          <X {...iconProps} size={13} />
        </button>
      )}
    </div>
  );
}

export function FilterPills<T extends string>({ label, options, value, onChange, counts }: {
  label: string;
  options: readonly T[];
  value: T;
  onChange: (next: T) => void;
  counts?: Partial<Record<T, number>>;
}) {
  return (
    <div role="group" aria-label={label} className="flex min-w-0 flex-wrap items-center gap-1.5">
      {options.map((option) => (
        <button
          type="button"
          key={option}
          aria-pressed={option === value}
          onClick={() => onChange(option)}
          className={`rounded-md border px-2.5 py-1 text-xs whitespace-nowrap transition-colors motion-reduce:transition-none ${option === value
            ? "border-[#303030] bg-[#141414] text-foreground"
            : "border-transparent text-[#9ca3af] hover:border-[#242424] hover:bg-white/[0.03] hover:text-foreground"}`}
        >
          {option}{counts?.[option] !== undefined && <span className="ml-1.5 text-[#737373] tabular-nums">{counts[option]}</span>}
        </button>
      ))}
    </div>
  );
}

export function jsonText(value: unknown) {
  if (typeof value === "string") {
    try {
      return JSON.stringify(JSON.parse(value), null, 2);
    } catch {
      return value;
    }
  }
  return JSON.stringify(value, null, 2) ?? "—";
}

const timeFormat = new Intl.RelativeTimeFormat("en-GB", { numeric: "auto", style: "short" });

export function relativeTime(value: string, now = Date.now()) {
  const seconds = Math.round((new Date(value).getTime() - now) / 1000);
  const absolute = Math.abs(seconds);
  if (absolute < 60) return timeFormat.format(seconds, "second");
  if (absolute < 3600) return timeFormat.format(Math.trunc(seconds / 60), "minute");
  if (absolute < 86_400) return timeFormat.format(Math.trunc(seconds / 3600), "hour");
  return timeFormat.format(Math.trunc(seconds / 86_400), "day");
}

export function formatToolName(name: string) {
  return name.replace(/_+/g, " ").replace(/\b[a-z]/g, (letter) => letter.toUpperCase()).trim();
}

export function formatAuthor(name?: string | null) {
  const trimmed = name?.trim();
  return trimmed ? trimmed : "Open-mode operator";
}

export function policyCategory(name: string) {
  if (name.startsWith("tool_")) return "kill-switch";
  if (name.startsWith("policy_") && name !== "policy_auto_approve") return "policy";
  return "guardrail";
}

export type PolicyFilter = "All" | "Policy Rules" | "Kill Switches";
export type ReviewFilter = "All" | "Pending" | "Approved" | "History";
export type ViewFilters = { policyFilter?: PolicyFilter; reviewFilter?: ReviewFilter };

export function formatFlagTitle(name: string) {
  if (name.startsWith("policy_")) return `${formatToolName(name.slice(7))} Policy`;
  return formatToolName(name.startsWith("tool_") ? name.slice(5) : name);
}

const amountFormat = new Intl.NumberFormat("en-US");

export function policyConfig(flag: FlagEval): Record<string, unknown> | null {
  let value = flag.value ?? flag.string_value;
  if (typeof value === "string") {
    try { value = JSON.parse(value); } catch { return null; }
  }
  return value !== null && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : null;
}

export function summarizePolicyRule(name: string, flag: FlagEval, category: string): string[] {
  if (category === "kill-switch") {
    return [flag.enabled ? "Tool is enabled and available to agents." : "Kill switch tripped — all calls to this tool are blocked."];
  }
  if (!flag.enabled && category === "policy") return ["Policy is disabled. These rules are inactive."];
  const config = policyConfig(flag);
  if (!config && name === "policy_auto_approve") {
    return [flag.enabled ? "Automatic policy approval is enabled." : "Disabled — changes require two-person approval."];
  }
  if (!config) return [flag.enabled ? "Guardrail is enabled." : "Guardrail is disabled."];
  const lines: string[] = [];
  if (Array.isArray(config.blocked_envs) && config.blocked_envs.length) {
    lines.push(`Blocked in ${config.blocked_envs.join(", ")}`);
  }
  if (typeof config.max_amount === "number") lines.push(`Max amount: $${amountFormat.format(config.max_amount)}`);
  if (Array.isArray(config.arg_rules) && config.arg_rules.length) {
    for (const rule of config.arg_rules) {
      if (rule === null || typeof rule !== "object" || !("field" in rule) || typeof rule.field !== "string" || !rule.field.trim()) continue;
      const r = rule as { field: string; allowed_values?: unknown[]; blocked_values?: unknown[] };
      const parts: string[] = [];
      if (Array.isArray(r.allowed_values) && r.allowed_values.length) {
        parts.push(`allow ${r.allowed_values.map((v) => String(v)).join(", ")}`);
      }
      if (Array.isArray(r.blocked_values) && r.blocked_values.length) {
        parts.push(`block ${r.blocked_values.map((v) => String(v)).join(", ")}`);
      }
      lines.push(parts.length ? `${r.field}: ${parts.join("; ")}` : `Filter on ${r.field}`);
    }
  }
  if (typeof config.max_actions_per_run === "number") {
    lines.push(`Limit: max ${amountFormat.format(config.max_actions_per_run)} actions per run`);
  }
  if (!lines.length) return ["Custom configuration — inspect JSON for details."];
  return lines.length > 3 ? [lines[0], lines[1], lines.slice(2).join("; ")] : lines;
}

