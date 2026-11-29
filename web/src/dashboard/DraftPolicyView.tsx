import { Check, ChevronDown, ChevronRight, Plus, RotateCcw, Trash2, X } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { DashboardBand, formatFlagTitle, formatToolName, friendlyError, policyConfig, SearchInput } from "./layout";
import { baseAction, darkAction, ImpactStats, JsonDisclosure, primaryAction, ReplayList, sectionTitle } from "./workflow";
import type { DraftResult } from "./api";
import type { DryRunReport, EnvironmentSummary, PolicyOp, RunWithCalls } from "./types";

type Scalar = string | number | boolean;
type ArgRule = { field: string; allowed_values?: Scalar[]; blocked_values?: Scalar[] };
const fallback = "This action requires human approval. Escalate to the on-call operator with the affected resource and incident reference.";

function hasValidPolicyConstraint(op: PolicyOp): boolean {
  if (!op.feature_name.startsWith("policy_")) return true;
  const cfg = op.remote_config ?? {};
  const hasAmount = typeof cfg.max_amount === "number" && cfg.max_amount >= 0;
  const hasEnvs = Array.isArray(cfg.blocked_envs) && cfg.blocked_envs.some((v) => typeof v === "string" && v.trim() !== "");
  const hasArgs = Array.isArray(cfg.arg_rules) && (cfg.arg_rules as ArgRule[]).some(
    (r) => typeof r.field === "string" && r.field.trim() !== "" && ((r.allowed_values?.length ?? 0) > 0 || (r.blocked_values?.length ?? 0) > 0),
  );
  const hasFallback = typeof cfg.fallback_message === "string" && cfg.fallback_message.trim() !== "";
  return hasFallback && (hasAmount || hasEnvs || hasArgs);
}

function initialOp(env: EnvironmentSummary, flag: string, segment?: string): PolicyOp {
  const override = segment ? env.overrides.find((item) => item.feature_name === flag && item.segment_name === segment) : undefined;
  const current = override ?? env.flags[flag];
  const config = current ? policyConfig(current) : null;
  return {
    type: segment ? "upsert_segment_override" : "set_environment_default", feature_name: flag,
    ...(segment ? { segment_name: segment } : {}), priority: override?.priority ?? 0,
    enabled: current?.enabled ?? true,
    remote_config: flag.startsWith("policy_") ? { ...config, fallback_message: config?.fallback_message || fallback } : null,
  };
}

function ruleValuePlaceholder(field: string, kind: "allowed" | "blocked"): string {
  const normalized = field.trim().toLowerCase();
  if (normalized === "channel") return kind === "allowed" ? "e.g. #ops, #incidents" : "e.g. #general, #announcements";
  if (normalized === "cluster") return kind === "allowed" ? "e.g. staging-cache" : "e.g. prod-primary";
  if (normalized === "env" || normalized === "environment") return kind === "allowed" ? "e.g. staging, dev" : "e.g. prod";
  if (normalized === "incident_id" || normalized === "ref_id") return "e.g. INC-1042";
  return kind === "allowed" ? "Add allowed value" : "Add blocked value";
}

function Tags({ label, values, onChange, typed = false, disabled, placeholder }: {
  label: string; values: Scalar[]; onChange: (values: Scalar[]) => void; typed?: boolean; disabled?: boolean; placeholder?: string;
}) {
  const [input, setInput] = useState("");
  const [error, setError] = useState("");
  function add() {
    const raw = input.trim();
    if (!raw) return;
    let value: Scalar = raw;
    if (typed) {
      try {
        const parsed: unknown = JSON.parse(raw);
        if (typeof parsed !== "string" && typeof parsed !== "number" && typeof parsed !== "boolean") {
          setError("Use text, a number, or true/false."); return;
        }
        value = parsed;
      } catch { value = raw; }
    }
    if (!values.some((item) => item === value)) onChange([...values, value]);
    setInput(""); setError("");
  }
  return <div className="min-w-0 space-y-2">
    <p className="text-xs text-[#8a8a8a]">{label}</p>
    {values.length > 0 && <div className="flex min-w-0 flex-wrap gap-1.5">
      {values.map((value) => <span key={JSON.stringify(value)} className="inline-flex max-w-full items-center gap-1.5 rounded-md border border-[#303030] bg-[#111] px-2 py-1 text-xs text-[#e5e5e5]">
        <span className="min-w-0 break-all font-mono">{typeof value === "string" ? value : JSON.stringify(value)}</span>
        <button type="button" disabled={disabled} aria-label={`Remove ${value} from ${label}`} onClick={() => onChange(values.filter((item) => item !== value))}
          className="inline-grid size-4 shrink-0 place-items-center rounded text-[#737373] transition-colors hover:bg-white/[0.08] hover:text-white disabled:pointer-events-none disabled:opacity-40">
          <X size={11} strokeWidth={2} aria-hidden="true" />
        </button>
      </span>)}
    </div>}
    <div className="flex min-w-0 gap-2">
      <input aria-label={label} value={input} disabled={disabled} placeholder={placeholder ?? (typed ? "Add value" : "Add a value")}
        onChange={(event) => { setInput(event.target.value); if (error) setError(""); }}
        onKeyDown={(event) => { if (event.key === "Enter") { event.preventDefault(); add(); } }}
        className="w-full min-w-0 rounded-md border border-[#262626] bg-[#0d0d0d] px-3 py-1.5 text-[13px] text-[#e5e5e5] placeholder:text-[#6b7280] transition-colors focus:border-[#4a4a4a] focus:outline-none disabled:opacity-40" />
      <button type="button" disabled={disabled || !input.trim()} className={darkAction + " shrink-0"} onClick={add}>Add</button>
    </div>
    {error && <p role="alert" className="text-xs text-[#fca5a5]">{error}</p>}
  </div>;
}

function StepHeading({ number, children }: { number: number; children: string }) {
  return <h2 className={`flex min-w-0 items-center gap-2.5 ${sectionTitle}`}>
    <span className="grid size-5 shrink-0 place-items-center rounded-full border border-[#303030] bg-[#111] font-mono text-xs text-[#d4d4d4]">{number}</span>{children}
  </h2>;
}

export function DraftPolicyView({ initialFlag, active, env, runs, onSubmit, onViewReviews, onSimulate, onDraft }: {
  initialFlag: string | null; active: boolean; env: EnvironmentSummary; runs: RunWithCalls[];
  onSubmit: (prompt: string, ops: PolicyOp[], report: DryRunReport) => Promise<number>;
  onViewReviews: (id: number) => void;
  onSimulate: (ops: PolicyOp[], signal: AbortSignal) => Promise<DryRunReport>;
  onDraft: (prompt: string, signal: AbortSignal) => Promise<DraftResult>;
}) {
  const tools = useMemo(() => new Set(env.tools?.map((tool) => tool.name) ?? runs.flatMap((run) => run.calls.map((call) => call.tool_name))), [env.tools, runs]);
  const flags = Object.keys(env.flags).filter((name) =>
    (name.startsWith("policy_") && name !== "policy_auto_approve" && tools.has(name.slice(7))) ||
    (name.startsWith("tool_") && tools.has(name.slice(5)))).sort();
  const startFlag = initialFlag && flags.includes(initialFlag) ? initialFlag : null;
  const [ops, setOps] = useState<PolicyOp[]>(() => startFlag ? [initialOp(env, startFlag)] : []);
  const [activeIndex, setActiveIndex] = useState(0);
  const [prompt, setPrompt] = useState(startFlag ? `Update ${formatFlagTitle(startFlag)}. Preview its impact before publishing.` : "");
  const [activePreset, setActivePreset] = useState<string | null>(null);
  const [pickerOpen, setPickerOpen] = useState(false);
  const [scopeOpen, setScopeOpen] = useState(false);
  const [escalationOpen, setEscalationOpen] = useState(false);
  const [customEnvOpen, setCustomEnvOpen] = useState(false);
  const [flagQuery, setFlagQuery] = useState("");
  const [submitted, setSubmitted] = useState<number | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const [drafting, setDrafting] = useState(false);
  const draftController = useRef<AbortController | null>(null);
  const pickerRef = useRef<HTMLDivElement>(null);
  const pickerButtonRef = useRef<HTMLButtonElement>(null);
  const scopeRef = useRef<HTMLDivElement>(null);
  const scopeButtonRef = useRef<HTMLButtonElement>(null);
  useEffect(() => () => draftController.current?.abort(), []);
  const [error, setError] = useState("");
  const [draftError, setDraftError] = useState("");
  const [draftNotice, setDraftNotice] = useState("");
  const [preview, setPreview] = useState<{ key: string; report?: DryRunReport; error?: string }>({ key: "" });
  const opsKey = JSON.stringify({ ops, environment: env.updated_at, calls: runs.flatMap((run) => run.calls.map((call) => call.id)) });
  const op = ops[activeIndex];
  const isSwitch = op?.feature_name.startsWith("tool_") ?? false;
  const config = op?.remote_config ?? {};
  const rules = Array.isArray(config.arg_rules) ? config.arg_rules as ArgRule[] : [];
  const blockedEnvs = Array.isArray(config.blocked_envs) ? config.blocked_envs.filter((value): value is string => typeof value === "string") : [];
  const toolName = op ? (isSwitch ? op.feature_name.slice(5) : op.feature_name.slice(7)) : "";
  const registeredTool = env.tools?.find((tool) => tool.name === toolName);
  const amountAvailable = !!toolName && ("amount" in (registeredTool?.input_schema?.properties ?? {}) || runs.some((run) => run.calls.some((call) => call.tool_name === toolName && "amount" in (call.arguments_json ?? {}))));
  const toolParams = useMemo(() => {
    if (!toolName) return [];
    const seen = new Set<string>();
    const ordered: string[] = [];
    const pushParam = (param: string) => {
      if (!param || seen.has(param)) return;
      if (param === "amount" && amountAvailable) return;
      seen.add(param);
      ordered.push(param);
    };
    for (const key of Object.keys(registeredTool?.input_schema?.properties ?? {})) pushParam(key);
    for (const run of runs) {
      for (const call of run.calls) {
        if (call.tool_name !== toolName || !call.arguments_json) continue;
        for (const key of Object.keys(call.arguments_json)) pushParam(key);
      }
    }
    return ordered.sort((a, b) => (a === "channel" ? -1 : b === "channel" ? 1 : 0));
  }, [toolName, registeredTool, runs, amountAvailable]);
  const unusedParams = toolParams.filter((param) => !rules.some((rule) => rule.field.trim() === param));
  const hasMaxAmount = typeof config.max_amount === "number";
  const fallbackText = typeof config.fallback_message === "string" ? config.fallback_message : "";
  const busy = submitting || drafting;
  const incompleteRule = ops.length > 0 && ops.some((item) => !hasValidPolicyConstraint(item));
  const pending = ops.length > 0 && !incompleteRule && preview.key !== opsKey;
  const report = ops.length > 0 && !incompleteRule && preview.key === opsKey ? preview.report : undefined;

  useEffect(() => {
    if (!active || (!pickerOpen && !scopeOpen)) return;
    function onPointerDown(event: PointerEvent) {
      const target = event.target as Node;
      if (pickerOpen && pickerRef.current && !pickerRef.current.contains(target)) {
        setPickerOpen(false);
        setFlagQuery("");
      }
      if (scopeOpen && scopeRef.current && !scopeRef.current.contains(target)) {
        setScopeOpen(false);
      }
    }
    function onKeyDown(event: KeyboardEvent) {
      if (event.key !== "Escape") return;
      if (pickerOpen) {
        event.preventDefault();
        setPickerOpen(false);
        setFlagQuery("");
        pickerButtonRef.current?.focus();
      }
      if (scopeOpen) {
        event.preventDefault();
        setScopeOpen(false);
        scopeButtonRef.current?.focus();
      }
    }
    document.addEventListener("pointerdown", onPointerDown);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [active, pickerOpen, scopeOpen]);

  useEffect(() => {
    if (!active || !ops.length || incompleteRule || preview.key === opsKey) return;
    const controller = new AbortController();
    const timer = setTimeout(() => {
      onSimulate(ops, controller.signal).then((result) => {
        if (!controller.signal.aborted) setPreview({ key: opsKey, report: result });
      }).catch((reason: unknown) => {
        if (!controller.signal.aborted) setPreview({ key: opsKey, error: friendlyError(reason, "Could not preview this policy right now. Adjust the rule and try again.") });
      });
    }, 350);
    return () => { clearTimeout(timer); controller.abort(); };
  }, [active, ops, opsKey, incompleteRule, onSimulate, preview.key]);

  function replaceOps(next: PolicyOp[]) {
    setOps(next); setSubmitted(null); setError(""); setDraftError(""); setDraftNotice(""); setActivePreset(null);
  }
  function updateOp(change: Partial<PolicyOp>) {
    replaceOps(ops.map((item, index) => index === activeIndex ? { ...item, ...change } : item));
  }
  function updateConfig(change: Record<string, unknown>) { updateOp({ remote_config: { ...config, ...change } }); }
  function updateRule(index: number, change: Partial<ArgRule>) {
    updateConfig({ arg_rules: rules.map((rule, position) => position === index ? { ...rule, ...change } : rule) });
  }
  function selectScope(segmentName: string) {
    updateOp({
      type: segmentName ? "upsert_segment_override" : "set_environment_default",
      segment_name: segmentName || undefined,
      priority: segmentName ? env.overrides.find((item) => item.feature_name === op?.feature_name && item.segment_name === segmentName)?.priority ?? 0 : 0,
    });
    setScopeOpen(false);
    scopeButtonRef.current?.focus();
  }
  function addArgRule(field: string) {
    updateConfig({ arg_rules: [...rules, { field, allowed_values: [], blocked_values: [] }] });
  }

  const examples = flags.filter((flag) => flag.startsWith("policy_")).slice(0, 6).map((flag) => {
    const tool = flag.slice(7);
    const registered = env.tools?.find((item) => item.name === tool);
    const sample = runs.flatMap((run) => run.calls).find((call) => call.tool_name === tool)?.arguments_json;
    const fields = registered?.input_schema?.properties ?? sample ?? {};
    if ("channel" in fields || tool.includes("confirmation") || tool.includes("incident")) return {
      flag, label: `Restrict ${formatToolName(tool)} channels`,
      prompt: `Only allow ${tool} in the internal #ops and #incidents channels. Use a channel allowlist, keep blocked_envs empty, preserve unrelated calls, and include an escalation message.`,
      config: { blocked_envs: [], arg_rules: [{ field: "channel", allowed_values: ["#ops", "#incidents"] }], fallback_message: fallback },
    };
    if ("amount" in fields) return {
      flag, label: `Cap ${formatToolName(tool)} at $2,500`,
      prompt: `Cap ${tool} at $2,500 and escalate larger amounts for human approval. Preserve unrelated tools.`,
      config: { max_amount: 2500, blocked_envs: [], fallback_message: fallback },
    };
    return {
      flag, label: `Block prod ${formatToolName(tool)}`,
      prompt: `Block ${tool} in production and escalate to the on-call operator. Keep staging and unrelated calls working.`,
      config: { blocked_envs: ["prod"], fallback_message: fallback },
    };
  }).slice(0, 3);

  const filteredFlags = flags.filter((flag) => `${flag} ${formatFlagTitle(flag)}`.toLowerCase().includes(flagQuery.toLowerCase()));

  async function draft() {
    if (!prompt.trim() || busy) return;
    setDrafting(true); setError(""); setDraftError(""); setDraftNotice("");
    const controller = new AbortController();
    draftController.current = controller;
    try {
      const result = await onDraft(prompt.trim(), controller.signal);
      if (controller.signal.aborted) return;
      if (!result.proposal.ops.length || result.proposal.ops.some((item) => !flags.includes(item.feature_name))) throw new Error("The draft targets a flag that is not available for a connected tool.");
      replaceOps(result.proposal.ops); setActiveIndex(0);
      const targetNames = [...new Set(result.proposal.ops.map((item) => formatFlagTitle(item.feature_name)))].join(", ");
      setDraftNotice(`Drafted ${result.proposal.ops.length === 1 ? "rule" : `${result.proposal.ops.length} changes`} for ${targetNames} — review it in Step 2 below.`);
    } catch (reason) { setDraftError(friendlyError(reason, "Could not draft a rule from that description. Try rephrasing or configure it below.")); }
    finally { setDrafting(false); }
  }

  async function submit() {
    if (!report || !prompt.trim() || busy || submitted !== null) return;
    setSubmitting(true); setError("");
    try { setSubmitted(await onSubmit(prompt.trim(), ops, report)); }
    catch (reason) { setError(friendlyError(reason, "Could not submit this review right now. Please try again.")); }
    finally { setSubmitting(false); }
  }

  function resetDraft() {
    setPrompt("");
    setActiveIndex(0);
    setOps([]);
    setSubmitted(null);
    setError("");
    setDraftError("");
    setDraftNotice("");
    setActivePreset(null);
    setCustomEnvOpen(false);
    setPreview({ key: "" });
  }

  useEffect(() => {
    if (!active && submitted !== null) resetDraft();
  }, [active, submitted]);

  return <DashboardBand className="dashboard-draft flex-1">
    <section className="min-w-0 space-y-8" aria-label="Create a policy review">
      <div className="min-w-0 space-y-3">
        <StepHeading number={1}>Describe</StepHeading>
        <label className="sr-only" htmlFor="policy-prompt">Describe your policy change</label>
        <textarea id="policy-prompt" rows={3} value={prompt} disabled={busy} placeholder="e.g. Block prod cache purges, or restrict incident updates to #ops"
          onChange={(event) => { setPrompt(event.target.value); setSubmitted(null); setActivePreset(null); }}
          className="w-full min-w-0 resize-none rounded-md border border-[#242424] bg-[#0c0c0c] p-3.5 text-[14px] leading-relaxed text-[#f2f2f2] placeholder:text-[#6b7280] transition-colors focus:border-[#4a4a4a] focus:outline-none disabled:opacity-40" />
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <button type="button" className={darkAction} disabled={busy || !prompt.trim() || !flags.length} onClick={draft}>{drafting ? "Drafting…" : "Draft"}</button>
          {examples.map((example) => <button key={example.flag} type="button" disabled={busy} aria-pressed={activePreset === example.flag}
            className={activePreset === example.flag ? baseAction + " border-[#4a4a4a] bg-[#181818] text-white" : darkAction}
            onClick={() => {
              replaceOps([{ ...initialOp(env, example.flag), enabled: true, remote_config: example.config }]);
              setPrompt(example.prompt); setActiveIndex(0); setActivePreset(example.flag);
            }}>{example.label}</button>)}
          <button type="button" className={darkAction + " ml-auto gap-1.5 text-[#9ca3af]"} disabled={busy || (!prompt && !ops.length)} onClick={resetDraft} title="Clear prompt and rule to start fresh">
            <RotateCcw size={12} strokeWidth={1.75} aria-hidden="true" />
            <span>Reset</span>
          </button>
          {!examples.length && <p className="text-[13px] text-[#8a8a8a]">No policy flags are provisioned for the connected tools.</p>}
        </div>
        {draftNotice && <div role="status" className="rounded-md border border-[#22c55e]/25 bg-[#22c55e]/5 px-3.5 py-2.5 text-[13px] leading-relaxed text-[#bbf7d0]">{draftNotice}</div>}
        {draftError && <div role="alert" className="rounded-md border border-[#ef4444]/30 bg-[#ef4444]/[0.06] px-3.5 py-2.5 text-[13px] leading-relaxed text-[#fca5a5]">{draftError}</div>}
      </div>
      <div className="min-w-0 space-y-3">
        <div className="flex min-w-0 flex-wrap items-center justify-between gap-3">
          <StepHeading number={2}>Rule</StepHeading>
          <div ref={pickerRef} className="relative min-w-0">
            <button
              ref={pickerButtonRef}
              type="button"
              disabled={busy}
              aria-haspopup="listbox"
              aria-expanded={pickerOpen}
              aria-controls="policy-options"
              className={darkAction + " max-w-full justify-between gap-2.5 bg-[#0d0d0d] text-left"}
              onClick={() => {
                setScopeOpen(false);
                setPickerOpen((prev) => {
                  if (prev) setFlagQuery("");
                  return !prev;
                });
              }}
            >
              <span className="truncate">{op ? formatFlagTitle(op.feature_name) : "Choose a connected tool policy"}</span>
              <ChevronDown size={14} strokeWidth={1.75} aria-hidden="true" className={`shrink-0 text-[#737373] transition-transform duration-150 ${pickerOpen ? "rotate-180 text-[#e5e5e5]" : ""}`} />
            </button>
            {pickerOpen && <div id="policy-options" role="listbox" aria-label="Connected tool policies" className="absolute right-0 z-20 mt-2 w-80 max-w-[85vw] min-w-0 space-y-2 rounded-md border border-[#303030] bg-[#0d0d0d] p-2.5 shadow-xl shadow-black/70">
              <SearchInput label="Search connected policies" placeholder="Search policies…" value={flagQuery} onChange={setFlagQuery} />
              <div className="max-h-60 min-w-0 space-y-0.5 overflow-y-auto">
                {filteredFlags.map((flag) => {
                  const selected = op?.feature_name === flag;
                  return (
                    <button
                      key={flag}
                      type="button"
                      role="option"
                      aria-selected={selected}
                      disabled={busy}
                      className={`flex w-full min-w-0 items-center justify-between gap-2.5 rounded-md px-2.5 py-2 text-left text-[13px] transition-colors duration-100 focus-visible:outline-offset-[-1px] ${selected ? "bg-[#171717] text-white" : "text-[#d4d4d4] hover:bg-white/[0.04] hover:text-white"}`}
                      onClick={() => {
                        const next = initialOp(env, flag);
                        replaceOps(ops.length ? ops.map((item, index) => index === activeIndex ? next : item) : [next]);
                        setPickerOpen(false);
                        setFlagQuery("");
                        setScopeOpen(false);
                      }}
                    >
                      <span className="min-w-0 flex-1">
                        <span className="block truncate font-medium">{formatFlagTitle(flag)}</span>
                        <span className="mt-0.5 block truncate font-mono text-[11px] text-[#737373]">{flag}</span>
                      </span>
                      {selected && <Check size={14} strokeWidth={2} className="shrink-0 text-[#22c55e]" aria-hidden="true" />}
                    </button>
                  );
                })}
                {filteredFlags.length === 0 && (
                  <p className="px-2.5 py-3 text-center text-xs text-[#737373]">No policies match that search.</p>
                )}
              </div>
            </div>}
          </div>
        </div>
        {ops.length > 1 && <div className="flex min-w-0 flex-wrap gap-2">{ops.map((item, index) => <button key={index} type="button" disabled={busy} className={activeIndex === index ? baseAction + " border-[#4a4a4a] bg-[#181818] text-white" : darkAction} aria-pressed={activeIndex === index} onClick={() => setActiveIndex(index)}>Change {index + 1}: {formatFlagTitle(item.feature_name)}</button>)}</div>}
        {!op && (
          <div className="rounded-md border border-dashed border-[#262626] bg-[#0a0a0a] px-5 py-8 text-center">
            <p className="text-[13px] font-medium text-[#d4d4d4]">No rule drafted yet</p>
            <p className="mt-1 text-xs leading-relaxed text-[#737373]">
              Describe what you want in Step 1 and click <span className="text-[#e5e5e5]">Draft</span>, pick a quick example, or choose a policy above to configure it manually.
            </p>
          </div>
        )}
        {op && <div className="min-w-0 divide-y divide-[#1e1e1e] rounded-md border border-[#242424] bg-[#0b0b0b] p-5">
          <header className="flex min-w-0 flex-wrap items-center justify-between gap-3 pb-4">
            <div className="min-w-0 space-y-0.5">
              <span className="block min-w-0 break-all font-mono text-xs text-[#9ca3af]">{op.feature_name}</span>
              {registeredTool?.description && <p className="text-xs text-[#737373]">{registeredTool.description}</p>}
            </div>
            <button type="button" role="switch" aria-checked={op.enabled} disabled={busy} aria-label="Rule status"
              className={baseAction + (op.enabled ? " border-[#22c55e]/30 bg-[#22c55e]/5 text-[#22c55e] hover:border-[#22c55e]/50 hover:bg-[#22c55e]/10" : isSwitch ? " border-[#ef4444]/40 bg-[#ef4444]/10 text-[#fca5a5] hover:border-[#ef4444]/60" : " border-[#303030] bg-[#111] text-[#9ca3af] hover:border-[#4a4a4a] hover:text-white")}
              onClick={() => updateOp({ enabled: !op.enabled })}>{isSwitch ? op.enabled ? "Enabled" : "Tripped" : op.enabled ? "Active" : "Paused"}</button>
          </header>
          {!isSwitch && <>
            <div className="space-y-3 py-3.5">
              <div className="flex flex-wrap items-center justify-between gap-3">
                <span id="scope-label" className="text-[13px] text-[#e5e5e5]">Scope</span>
                <div ref={scopeRef} className="relative min-w-0">
                  <button
                    ref={scopeButtonRef}
                    type="button"
                    disabled={busy}
                    aria-labelledby="scope-label"
                    aria-haspopup="listbox"
                    aria-expanded={scopeOpen}
                    aria-controls="scope-options"
                    onClick={() => { setPickerOpen(false); setScopeOpen((prev) => !prev); }}
                    className="inline-flex min-h-8 min-w-[168px] max-w-full items-center justify-between gap-3 rounded-md border border-[#262626] bg-[#0d0d0d] px-3 py-1.5 text-[13px] text-[#e5e5e5] transition-colors duration-150 hover:border-[#404040] hover:bg-[#141414] hover:text-white disabled:cursor-not-allowed disabled:opacity-40"
                  >
                    <span className="truncate font-mono text-xs">{op.segment_name ?? "All agents"}</span>
                    <ChevronDown size={14} strokeWidth={1.75} aria-hidden="true" className={`shrink-0 text-[#737373] transition-transform duration-150 ${scopeOpen ? "rotate-180 text-[#e5e5e5]" : ""}`} />
                  </button>
                  {scopeOpen && (
                    <div id="scope-options" role="listbox" aria-label="Target scope" className="absolute right-0 z-20 mt-2 w-64 max-w-[80vw] space-y-0.5 rounded-md border border-[#303030] bg-[#0d0d0d] p-1.5 shadow-xl shadow-black/70">
                      {[{ name: "", label: "All agents", meta: "Environment default" }, ...env.segments.map((segment) => ({
                        name: segment.name,
                        label: segment.name,
                        meta: env.overrides.some((item) => item.feature_name === op.feature_name && item.segment_name === segment.name) ? "Override" : "Segment",
                      }))].map((option) => {
                        const selected = (op.segment_name ?? "") === option.name;
                        return (
                          <button
                            key={option.name || "__all__"}
                            type="button"
                            role="option"
                            aria-selected={selected}
                            disabled={busy}
                            onClick={() => selectScope(option.name)}
                            className={`flex w-full min-w-0 items-center justify-between gap-2.5 rounded-md px-2.5 py-2 text-left text-[13px] transition-colors duration-100 focus-visible:outline-offset-[-1px] ${selected ? "bg-[#171717] text-white" : "text-[#d4d4d4] hover:bg-white/[0.04] hover:text-white"}`}
                          >
                            <span className="min-w-0 flex-1">
                              <span className={`block truncate ${option.name ? "font-mono text-xs" : "font-medium"}`}>{option.label}</span>
                              <span className="block text-[11px] text-[#737373]">{option.meta}</span>
                            </span>
                            {selected && <Check size={14} strokeWidth={2} className="shrink-0 text-[#22c55e]" aria-hidden="true" />}
                          </button>
                        );
                      })}
                    </div>
                  )}
                </div>
              </div>
              {op.segment_name && <div className="flex flex-wrap items-center justify-between gap-3">
                <label htmlFor="segment-priority" className="text-[13px] text-[#9ca3af]">Segment priority</label>
                <input id="segment-priority" type="number" min={0} step={1} value={op.priority} disabled={busy}
                  onChange={(event) => updateOp({ priority: Math.max(0, Math.floor(event.target.valueAsNumber || 0)) })}
                  className="w-24 rounded-md border border-[#262626] bg-[#0d0d0d] px-3 py-1.5 text-[13px] text-[#e5e5e5] tabular-nums transition-colors focus:border-[#4a4a4a] focus:outline-none disabled:opacity-40" />
              </div>}
            </div>
            <div className="space-y-3 py-3.5">
              <p className="text-[13px] text-[#e5e5e5]">Block environments</p>
              <div className="flex min-w-0 flex-wrap items-center gap-2">{["prod", "staging", ...blockedEnvs.filter((name) => name !== "prod" && name !== "staging")].map((name) => <button key={name} type="button" disabled={busy} aria-pressed={blockedEnvs.includes(name)}
                className={baseAction + (blockedEnvs.includes(name) ? " border-[#ef4444]/40 bg-[#ef4444]/10 text-[#fca5a5] hover:border-[#ef4444]/60" : " border-[#2a2a2a] bg-[#121212] text-[#9ca3af] hover:border-[#4a4a4a] hover:text-white")}
                onClick={() => updateConfig({ blocked_envs: blockedEnvs.includes(name) ? blockedEnvs.filter((value) => value !== name) : [...blockedEnvs, name] })}>{name}</button>)}
                <button type="button" disabled={busy} className={darkAction} aria-expanded={customEnvOpen} onClick={() => setCustomEnvOpen(!customEnvOpen)}>+ Custom</button>
              </div>
              {customEnvOpen && <Tags key={op.feature_name + (op.segment_name ?? "") + "-env"} label="Custom environments" placeholder="e.g. qa, preview" disabled={busy} values={blockedEnvs.filter((name) => name !== "prod" && name !== "staging")} onChange={(values) => updateConfig({ blocked_envs: [...blockedEnvs.filter((name) => name === "prod" || name === "staging"), ...values] })} />}
            </div>
            {(amountAvailable || hasMaxAmount) && <div className="flex flex-wrap items-center justify-between gap-3 py-3.5">
              <div className="flex items-center gap-3">
                <button
                  type="button"
                  role="switch"
                  id="max-amount-toggle"
                  aria-checked={hasMaxAmount}
                  disabled={busy}
                  onClick={() => {
                    const next = { ...config };
                    if (hasMaxAmount) delete next.max_amount;
                    else next.max_amount = 2500;
                    updateOp({ remote_config: next });
                  }}
                  className={`relative inline-flex h-5 w-9 shrink-0 cursor-pointer items-center rounded-full border transition-colors duration-150 disabled:cursor-not-allowed disabled:opacity-40 ${hasMaxAmount ? "border-[#22c55e]/50 bg-[#22c55e]/20" : "border-[#303030] bg-[#141414] hover:border-[#4a4a4a]"}`}
                >
                  <span className={`inline-block size-3.5 rounded-full transition-transform duration-150 ${hasMaxAmount ? "translate-x-[18px] bg-[#22c55e]" : "translate-x-[3px] bg-[#737373]"}`} />
                </button>
                <label htmlFor="max-amount-toggle" className="cursor-pointer text-[13px] text-[#e5e5e5]">Maximum amount</label>
              </div>
              {hasMaxAmount && (
                <div className="flex items-center rounded-md border border-[#262626] bg-[#0d0d0d] px-2.5 py-1.5 focus-within:border-[#4a4a4a]">
                  <span className="mr-1 font-mono text-xs text-[#737373]" aria-hidden="true">$</span>
                  <input aria-label="Maximum amount" type="number" min={0} step="any" disabled={busy} value={config.max_amount as number}
                    onChange={(event) => updateConfig({ max_amount: Math.max(0, event.target.valueAsNumber || 0) })}
                    className="w-24 min-w-0 bg-transparent font-mono text-[13px] text-[#e5e5e5] tabular-nums focus:outline-none" />
                </div>
              )}
            </div>}
            <div className="min-w-0 space-y-4 py-3.5">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <p className="text-[13px] text-[#e5e5e5]">Argument rules</p>
                {toolParams.length > 0 && (
                  <span className="font-mono text-[11px] text-[#737373]">Tool params: {toolParams.join(", ")}</span>
                )}
              </div>
              <div className="flex flex-wrap gap-2">
                {!amountAvailable && !hasMaxAmount && <button type="button" disabled={busy} className={darkAction} onClick={() => updateConfig({ max_amount: 2500 })}>+ Amount cap</button>}
                {unusedParams.map((param) => (
                  <button
                    key={param}
                    type="button"
                    disabled={busy}
                    className={darkAction + " gap-1.5"}
                    onClick={() => addArgRule(param)}
                  >
                    <Plus size={12} strokeWidth={2} className="text-[#9ca3af]" aria-hidden="true" />
                    <span>Filter by <span className="font-mono">{param}</span></span>
                  </button>
                ))}
                <button type="button" disabled={busy} className={darkAction} onClick={() => addArgRule(unusedParams[0] ?? toolParams[0] ?? "")}>+ Argument rule</button>
              </div>
              {rules.map((rule, index) => <div key={index} className="min-w-0 space-y-3.5 rounded-md border border-[#242424] bg-[#080808] p-3.5">
                <div className="space-y-2">
                  <div className="flex min-w-0 items-center gap-2">
                    <input aria-label={`Argument field ${index + 1}`} value={rule.field} disabled={busy}
                      placeholder={toolParams[0] ? `Parameter name (e.g. ${toolParams[0]})` : "Parameter name"}
                      onChange={(event) => updateRule(index, { field: event.target.value })}
                      className="w-full min-w-0 rounded-md border border-[#262626] bg-[#0d0d0d] px-3 py-1.5 font-mono text-[13px] text-[#e5e5e5] placeholder:font-sans placeholder:text-[#6b7280] transition-colors focus:border-[#4a4a4a] focus:outline-none disabled:opacity-40" />
                    <button type="button" disabled={busy}
                      className={darkAction + " shrink-0 gap-1.5 hover:border-[#ef4444]/40 hover:bg-[#ef4444]/10 hover:text-[#fca5a5]"}
                      onClick={() => updateConfig({ arg_rules: rules.filter((_, position) => position !== index) })}>
                      <Trash2 size={12} strokeWidth={1.75} aria-hidden="true" />
                      <span>Remove</span>
                    </button>
                  </div>
                  {toolParams.length > 0 && (
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="text-[11px] text-[#737373]">Parameters:</span>
                      {toolParams.map((param) => {
                        const active = rule.field.trim() === param;
                        return (
                          <button
                            key={param}
                            type="button"
                            disabled={busy}
                            aria-pressed={active}
                            onClick={() => updateRule(index, { field: param })}
                            className={`rounded border px-2 py-0.5 font-mono text-[11px] transition-colors ${active ? "border-[#4a4a4a] bg-[#181818] text-white" : "border-[#242424] bg-[#0d0d0d] text-[#8a8a8a] hover:border-[#3a3a3a] hover:text-[#e5e5e5]"}`}
                          >
                            {param}
                          </button>
                        );
                      })}
                    </div>
                  )}
                </div>
                <Tags label={`Allowed values for ${rule.field.trim() || `rule ${index + 1}`}`} typed disabled={busy}
                  placeholder={ruleValuePlaceholder(rule.field, "allowed")}
                  values={rule.allowed_values ?? []} onChange={(values) => updateRule(index, { allowed_values: values })} />
                <Tags label={`Blocked values for ${rule.field.trim() || `rule ${index + 1}`}`} typed disabled={busy}
                  placeholder={ruleValuePlaceholder(rule.field, "blocked")}
                  values={rule.blocked_values ?? []} onChange={(values) => updateRule(index, { blocked_values: values })} />
              </div>)}
            </div>
            <div className="py-3.5">
              <details
                open={escalationOpen}
                onToggle={(event) => setEscalationOpen(event.currentTarget.open)}
                className="min-w-0 w-full"
              >
                <summary className="flex cursor-pointer list-none items-center justify-between gap-3 rounded-md px-2.5 py-2 -mx-2.5 text-[13px] font-medium text-[#9ca3af] transition-colors duration-150 hover:bg-white/[0.03] hover:text-[#f2f2f2] focus-visible:outline-1 focus-visible:outline-[#ddd] focus-visible:outline-offset-2 [&::-webkit-details-marker]:hidden">
                  <span className="flex min-w-0 items-center gap-2">
                    <ChevronRight size={14} strokeWidth={1.75} aria-hidden="true" className={`shrink-0 transition-transform duration-150 ${escalationOpen ? "rotate-90 text-[#e5e5e5]" : "text-[#737373]"}`} />
                    <span>Escalation message</span>
                    {!fallbackText.trim() && (
                      <span className="rounded border border-[#ef4444]/30 bg-[#ef4444]/10 px-1.5 py-0.5 text-[11px] font-normal text-[#fca5a5]">Required</span>
                    )}
                  </span>
                  {!escalationOpen && fallbackText.trim() && (
                    <span className="max-w-[55%] truncate text-xs font-normal text-[#6b7280]">{fallbackText.trim()}</span>
                  )}
                </summary>
                <div className="mt-2.5 space-y-2">
                  <label className="sr-only" htmlFor="fallback-message">Escalation message (required)</label>
                  <textarea
                    id="fallback-message"
                    required
                    rows={3}
                    value={fallbackText}
                    disabled={busy}
                    placeholder="Explain why this call was escalated and what operator approval is required…"
                    onChange={(event) => updateConfig({ fallback_message: event.target.value })}
                    className="w-full min-w-0 resize-none rounded-md border border-[#262626] bg-[#0d0d0d] p-3 text-[13px] leading-relaxed text-[#e5e5e5] placeholder:text-[#6b7280] transition-colors focus:border-[#4a4a4a] focus:outline-none disabled:opacity-40"
                  />
                  <p className={`text-xs ${fallbackText.trim() ? "text-[#737373]" : "text-[#fca5a5]"}`}>
                    {fallbackText.trim()
                      ? "Sent back to the agent when this rule blocks a call."
                      : "Required — sent back to the agent when this rule blocks a call."}
                  </p>
                </div>
              </details>
            </div>
          </>}
          <div className="pt-3.5">
            <JsonDisclosure key={op.feature_name} label="Flagsmith JSON" value={op} />
          </div>
        </div>}
      </div>
      <div className="min-w-0 space-y-3">
        <StepHeading number={3}>Submit</StepHeading>
        {submitted !== null ? <div role="status" className="flex min-w-0 flex-wrap items-center justify-between gap-3 rounded-md border border-[#22c55e]/25 bg-[#22c55e]/5 p-4 text-[13px] text-[#b3b3b3]">
          <span>Review #{submitted} sent for approval</span><button type="button" className={darkAction} onClick={() => onViewReviews(submitted)}>Open in Reviews →</button>
        </div> : <div className="flex min-w-0 flex-wrap items-center justify-between gap-3 rounded-md border border-[#242424] bg-[#0b0b0b] p-4">
          <p className="min-w-0 flex-1 basis-52 text-[13px] leading-relaxed text-[#9ca3af]">Requires operator approval before going live.</p>
          <button type="button" className={primaryAction} disabled={busy || !prompt.trim() || !report || pending} onClick={submit}>{submitting ? "Submitting…" : "Submit for Review"}</button>
        </div>}
        {error && <div role="alert" className="rounded-md border border-[#ef4444]/30 bg-[#ef4444]/[0.06] p-3.5 text-[13px] leading-relaxed text-[#fca5a5]">{error}</div>}
      </div>
    </section>
    <section className="min-w-0 space-y-5 lg:sticky lg:top-6 lg:self-start" aria-labelledby="simulated-impact" aria-busy={pending}>
      <h2 id="simulated-impact" className={sectionTitle}>Simulated Impact</h2>
      {!ops.length || incompleteRule ? <p className="text-[13px] text-[#8a8a8a]">Pick an example or add a rule to preview impact.</p>
        : pending ? <p role="status" className="text-[13px] text-[#8a8a8a]">Replaying the latest rule against recorded calls…</p>
        : preview.error ? <div role="alert" className="space-y-1 rounded-md border border-[#ef4444]/30 bg-[#ef4444]/[0.06] p-4">
          <p className="text-[13px] font-medium text-[#fecaca]">Preview unavailable</p>
          <p className="text-[13px] leading-relaxed text-[#fca5a5]">{preview.error}</p>
        </div>
        : report && <>
          <p className="text-[13px] text-[#8a8a8a]">{report.total_calls} recorded calls across all replay outcomes</p>
          <ImpactStats report={report} />
          <p className="rounded-md border border-[#242424] bg-[#0b0b0b] p-4 text-[13px] leading-relaxed text-[#b3b3b3]">{report.summary_line}</p>
          <ReplayList report={report} fade />
        </>}
    </section>
  </DashboardBand>;
}
