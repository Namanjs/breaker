import { Flag, Layers3, Shield, ToggleLeft } from "lucide-react";
import { useState } from "react";
import { connectedFlags, connectedOverrides, DashboardBand, FilterPills, formatFlagTitle, policyConfig, summarizePolicyRule, jsonText, Metric, policyCategory, SearchInput, StatusPill, type PolicyFilter } from "./layout";
import type { EnvironmentSummary, FeatureOverride, FlagEval } from "./types";

const policyFilters = ["All", "Policy Rules", "Kill Switches"] as const;
const categoryTitles = { policy: "Policy rule", "kill-switch": "Kill switch", guardrail: "Guardrail" };
function FlagState({ enabled, category }: { enabled: boolean; category?: string }) {
  if (!enabled && category === "kill-switch") return <StatusPill tone="red">Tripped</StatusPill>;
  return <StatusPill tone={enabled ? "emerald" : "neutral"}>{enabled ? "Enabled" : "Disabled"}</StatusPill>;
}

function isConfiguredPolicy(flag: FlagEval, overrides: FeatureOverride[]): boolean {
  return flag.enabled || policyConfig(flag) !== null || overrides.length > 0;
}

function importance(category: string, enabled: boolean) {
  if (category === "policy") return enabled ? 0 : 2;
  if (category === "kill-switch") return enabled ? 4 : 1;
  return enabled ? 3 : 5;
}

function FlagCard({ name, flag, overrides, onDraft, draftable }: {
  name: string;
  flag: FlagEval;
  overrides: FeatureOverride[];
  onDraft: (flagName: string) => void;
  draftable: boolean;
}) {
  const category = policyCategory(name);
  const [showJSON, setShowJSON] = useState(false);
  const rule = policyConfig(flag);
  const summary = summarizePolicyRule(name, flag, category);
  const categoryTitle = categoryTitles[category];
  const tags = category === "kill-switch" ? ["Tool visibility"]
    : overrides.length > 0 ? [...new Set(overrides.map((override) => override.segment_name))]
    : ["Environment default"];

  return (
    <article className="flex min-w-0 flex-col rounded-lg border border-[#242424] bg-[#0a0a0a] p-5">
      <div className="flex min-w-0 flex-wrap items-start justify-between gap-2">
        <div className="min-w-0 flex-1 basis-36">
          <h3 className="text-[14.5px] font-medium text-[#f5f5f5]">{formatFlagTitle(name)}</h3>
          <p className="mt-1 truncate font-mono text-[12px] text-[#737373]" title={name}>{name}</p>
        </div>
        <FlagState enabled={flag.enabled} category={category} />
      </div>
      <div className="flex min-w-0 items-center justify-between gap-2 pt-3 pb-3">
        <StatusPill tone={category === "kill-switch" ? "sky" : category === "policy" ? "amber" : "neutral"}>{categoryTitle}</StatusPill>
        {rule && (
          <button type="button" aria-label={`Inspect JSON for ${name}`} aria-expanded={showJSON}
            aria-controls={showJSON ? `flag-json-${name}` : undefined}
            onClick={() => setShowJSON((current) => !current)}
            className="rounded-md border border-[#262626] bg-[#111] px-2 py-0.5 text-[12px] font-medium text-[#9ca3af] hover:border-[#3f3f3f] hover:text-[#f2f2f2]">
            JSON
          </button>
        )}
      </div>
      <div className="min-w-0 pb-5">
        <div className="min-h-[88px] min-w-0 rounded-md border border-[#1f1f1f] bg-[#070707] p-3.5">
          {showJSON && rule ? (
            <pre id={`flag-json-${name}`} tabIndex={0} aria-label={`Remote config for ${name}`}
              className="max-h-36 min-w-0 overflow-auto font-mono text-[12px] leading-relaxed text-[#a3a3a3]">{jsonText(rule)}</pre>
          ) : (
            <div className={`space-y-1 text-[13px] leading-relaxed break-words ${category === "kill-switch" && !flag.enabled ? "text-[#fca5a5]" : "text-[#b3b3b3]"}`}>
              {summary.map((line) => <p key={line}>{line}</p>)}
            </div>
          )}
        </div>
      </div>

      <dl className="mt-auto grid min-w-0 grid-cols-3 divide-x divide-[#1f1f1f] border-y border-[#1f1f1f]">
        <div className="min-w-0 px-3 py-2.5">
          <dt className="text-[12px] text-[#9ca3af]">Type</dt>
          <dd className="mt-0.5 truncate font-sans text-[12px] text-[#e5e5e5]" title={categoryTitle}>{categoryTitle}</dd>
        </div>
        <div className="min-w-0 px-3 py-2.5">
          <dt className="text-[12px] text-[#9ca3af]">Overrides</dt>
          <dd className="mt-0.5 font-sans text-[12px] text-[#e5e5e5] tabular-nums">{overrides.length}</dd>
        </div>
        <div className="min-w-0 px-3 py-2.5">
          <dt className="text-[12px] text-[#9ca3af]">Scope</dt>
          <dd className="mt-0.5 truncate font-sans text-[12px] text-[#e5e5e5]" title={overrides.length ? "Environment + segments" : "Environment"}>
            {overrides.length ? "Segmented" : "Environment"}
          </dd>
        </div>
      </dl>

      <div className="flex min-w-0 flex-wrap items-center justify-between gap-2 pt-4">
        <div className="flex min-w-0 flex-wrap gap-1">
          {tags.map((tag) => (
            <span key={tag} title={tag} className="max-w-full truncate rounded border border-[#242424] px-1.5 py-0.5 font-sans text-[12px] text-[#9ca3af]">{tag}</span>
          ))}
        </div>
        <button
          type="button"
          onClick={() => onDraft(name)} disabled={!draftable}
          title={draftable ? undefined : "This flag is operator-managed or belongs to a tool outside the connected upstreams."}
          aria-label={`Draft change for ${name}`}
          className="h-8 shrink-0 rounded-md border border-[#262626] bg-[#0d0d0d] px-2.5 text-xs font-medium whitespace-nowrap text-[#e5e5e5] transition-colors hover:border-[#404040] hover:bg-[#141414] disabled:cursor-not-allowed disabled:opacity-40 motion-reduce:transition-none"
        >
          Draft change
        </button>
      </div>
    </article>
  );
}

export function PoliciesView({ env, filter, onFilterChange, onDraftForFlag }: {
  env: EnvironmentSummary;
  filter: PolicyFilter;
  onFilterChange: (filter: PolicyFilter) => void;
  onDraftForFlag: (flagName: string) => void;
}) {
  const [query, setQuery] = useState("");
  const overrides = connectedOverrides(env);
  const flags = connectedFlags(env)
    .map(([name, flag]) => ({
      name,
      flag,
      category: policyCategory(name),
      overrides: overrides.filter((override) => override.feature_name === name),
    }))
    .filter((entry) => entry.category !== "policy" || isConfiguredPolicy(entry.flag, entry.overrides))
    .sort((a, b) => importance(a.category, a.flag.enabled) - importance(b.category, b.flag.enabled) || a.name.localeCompare(b.name));
  const term = query.trim().toLowerCase();
  const visible = flags.filter(({ name, flag, category, overrides }) => {
    if (filter === "Policy Rules" && category !== "policy") return false;
    if (filter === "Kill Switches" && category !== "kill-switch") return false;
    return !term || [name, formatFlagTitle(name), ...summarizePolicyRule(name, flag, category), flag.string_value, jsonText(flag.value), ...overrides.flatMap((override) => [override.segment_name, override.string_value])]
      .some((value) => value.toLowerCase().includes(term));
  });
  const policyCount = flags.filter((entry) => entry.category === "policy").length;
  const enabledPolicies = flags.filter((entry) => entry.category === "policy" && entry.flag.enabled).length;
  const switches = flags.filter((entry) => entry.category === "kill-switch").length;

  const groups = filter === "All" ? [
    {
      title: "Policy Rules",
      description: "Remote-config guardrails evaluated per call",
      items: visible.filter((entry) => entry.category === "policy"),
      alwaysShow: !term,
    },
    {
      title: "Tool Kill Switches",
      description: "Instant on/off tool visibility switches",
      items: visible.filter((entry) => entry.category === "kill-switch"),
      alwaysShow: false,
    },
    {
      title: "Other Flags",
      description: "Additional environment controls",
      items: visible.filter((entry) => entry.category === "guardrail"),
      alwaysShow: false,
    },
  ].filter((group) => group.items.length > 0 || group.alwaysShow) : [{
    title: "",
    description: "",
    items: visible,
    alwaysShow: filter === "Policy Rules" && !term,
  }];

  return (
    <>
      <DashboardBand className="dashboard-tiles auto-rows-[minmax(128px,auto)]">
        <Metric icon={Flag} label="TOTAL FLAGS" value={flags.length} note={<StatusPill tone="sky">Flagsmith</StatusPill>} />
        <Metric icon={Shield} label="ENABLED POLICIES" value={enabledPolicies} note={<StatusPill tone="emerald">Enabled</StatusPill>} />
        <Metric icon={ToggleLeft} label="KILL SWITCHES" value={switches} note={<StatusPill tone="sky">Switchable</StatusPill>} />
        <Metric icon={Layers3} label="SEGMENT OVERRIDES" value={overrides.length} note={<StatusPill tone="neutral">{env.segments.length} segments</StatusPill>} />
      </DashboardBand>

      <DashboardBand>
        <section className="min-w-0" aria-labelledby="flagsmith-policies">
          <div className="mb-4 flex min-w-0 flex-wrap items-center justify-between gap-3">
            <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1">
              <h2 id="flagsmith-policies" className="text-[15px] font-medium tracking-[-0.01em] text-[#f5f5f5]">Flagsmith Policies</h2>
              <span className="min-w-0 rounded-md border border-[#242424] bg-[#0d0d0d] px-1.5 py-0.5 text-[12px] text-[#8a8a8a] tabular-nums">Project {env.project_id} / Env {env.environment_id}</span>
            </div>
            <div className="flex min-w-0 flex-wrap items-center gap-3">
              <SearchInput label="Search flags" placeholder="Search flags, rules, envs..." value={query} onChange={setQuery} />
              <FilterPills label="Filter flags" options={policyFilters} value={filter} onChange={onFilterChange} counts={{ All: flags.length, "Policy Rules": policyCount, "Kill Switches": switches }} />
            </div>
          </div>
          <div className="min-w-0 space-y-8">
            {groups.map((group) => <section key={group.title || filter} className="min-w-0 space-y-4" aria-label={group.title || filter}>
              {group.title && <header className="space-y-1">
                <h3 className="text-[15px] font-medium tracking-[-0.01em] text-[#f5f5f5]">{group.title}</h3>
                <p className="text-[13px] leading-relaxed text-[#8a8a8a]">{group.description}</p>
              </header>}
              {group.items.length > 0 ? (
                <div className="grid min-w-0 grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-3">
                  {group.items.map(({ name, flag, overrides }) => (
                    <FlagCard key={name} name={name} flag={flag} overrides={overrides} onDraft={onDraftForFlag}
                      draftable={name !== "policy_auto_approve" && (name.startsWith("policy_") || name.startsWith("tool_")) &&
                        (env.tools === undefined || env.tools.some((tool) => name === `policy_${tool.name}` || name === `tool_${tool.name}`))} />
                  ))}
                </div>
              ) : (
                <div className="rounded-lg border border-dashed border-[#242424] bg-[#0a0a0a] px-5 py-6">
                  <p className="text-[13px] text-[#9ca3af]">No active policies yet. Draft and approve a policy to see it here.</p>
                </div>
              )}
            </section>)}
          </div>
          {!visible.length && !groups.some((group) => group.alwaysShow) && (
            <p className="border-t border-[#242424] py-5 text-sm text-[#9ca3af]">No flags match this search and filter.</p>
          )}
        </section>
      </DashboardBand>

      <DashboardBand className="dashboard-band-flush flex-1">
        <section className="min-w-0" aria-labelledby="segment-overrides">
          <h2 id="segment-overrides" className="mb-4 text-[15px] font-medium tracking-[-0.01em] text-[#f5f5f5]">Segment Overrides</h2>
          <div className="relative min-w-0 overflow-x-auto">
            <table className="dashboard-table min-w-[715px] table-fixed text-[13px] leading-5" aria-labelledby="segment-overrides">
              <thead>
                <tr>
                  <th scope="col" className="w-[23%]">Feature</th>
                  <th scope="col" className="w-[24%]">Segment</th>
                  <th scope="col" className="w-[90px]">Priority</th>
                  <th scope="col" className="w-[112px]">State</th>
                  <th scope="col">Remote config</th>
                </tr>
              </thead>
              <tbody>
                {overrides.map((override) => {
                  const rule = jsonText(override.value ?? (override.string_value || null));
                  return (
                    <tr key={`${override.feature_name}:${override.segment_name}`}>
                      <td><span className="block min-w-0 truncate font-mono text-[#e5e5e5]" title={override.feature_name}>{override.feature_name}</span></td>
                      <td><span className="block min-w-0 truncate font-mono text-[#a3a3a3]" title={override.segment_name}>{override.segment_name}</span></td>
                      <td className="text-[#d4d4d4] tabular-nums">{override.priority}</td>
                      <td><FlagState enabled={override.enabled} category={policyCategory(override.feature_name)} /></td>
                      <td><span className="block min-w-0 truncate text-[#a3a3a3]" title={rule}>{summarizePolicyRule(override.feature_name, override, policyCategory(override.feature_name)).join(" · ")}</span></td>
                    </tr>
                  );
                })}
                {!overrides.length && <tr><td colSpan={5} className="text-[#9ca3af]">No segment overrides configured for connected tools.</td></tr>}
              </tbody>
            </table>
          </div>
        </section>
      </DashboardBand>
    </>
  );
}
