import { useState } from "react";
import { DashboardBand, FilterPills, formatAuthor, formatToolName, friendlyError, relativeTime, StatusPill, type Tone } from "./layout";
import { darkAction, DecisionPill, detailPane, JsonDisclosure, OpCard, primaryAction, queuePane, sectionTitle } from "./workflow";
import type { DeploymentWithVerification } from "./types";

const filters = ["All", "Applied", "Needs Attention", "Rolled Back"] as const;
type Filter = typeof filters[number];
const needsAttention = (deployment: DeploymentWithVerification) => deployment.status === "publishing" || deployment.status === "failed" ||
  deployment.verification?.status === "regression_detected" || deployment.verification?.status === "out_of_scope_discrepancy";
const matchesFilter = (deployment: DeploymentWithVerification, filter: Filter) => filter === "All" ||
  (filter === "Applied" ? deployment.status === "applied" : filter === "Rolled Back" ? deployment.status === "rolled_back" : needsAttention(deployment));
const statuses = { applied: { label: "Applied", tone: "emerald" }, publishing: { label: "Publishing", tone: "sky" }, rolled_back: { label: "Rolled back", tone: "neutral" }, failed: { label: "Failed", tone: "red" } } as const;
const verificationStates = {
  verified: { label: "Verified", tone: "emerald" }, regression_detected: { label: "Regression", tone: "red" },
  out_of_scope_discrepancy: { label: "Out-of-scope", tone: "amber" }, insufficient_evidence: { label: "Awaiting traffic", tone: "neutral" },
} as const;
const outcomes: Record<string, string> = {
  blocked_as_expected: "Blocked as expected", unexpected_allow: "Unexpected allow", unexpected_block: "Unexpected block",
  out_of_scope_unexpected_allow: "Out-of-scope allow", out_of_scope_mismatched_block: "Out-of-scope block mismatch",
  preserved_allow: "Preserved allow", blocked_other: "Blocked by another rule", mismatched_block: "Block did not match the prediction",
};

function VerificationPill({ deployment }: { deployment: DeploymentWithVerification }) {
  if (deployment.status !== "applied") return null;
  const state = verificationStates[deployment.verification?.status ?? "insufficient_evidence"];
  return <StatusPill tone={state.tone}>{state.label}</StatusPill>;
}

export function DeploymentsView({ deployments, onRevert, onReconcile }: {
  deployments: DeploymentWithVerification[];
  onRevert: (id: number) => string | null | Promise<string | null>;
  onReconcile: (id: number) => string | null | Promise<string | null>;
}) {
  const [filter, setFilter] = useState<Filter>("All");
  const [selection, setSelection] = useState<number | null>(null);
  const [confirmRevert, setConfirmRevert] = useState<number | null>(null);
  const [notice, setNotice] = useState("");
  const [acting, setActing] = useState(false);
  async function act(id: number, type: "revert" | "reconcile") {
    if (acting) return;
    setActing(true);
    try {
      const error = await (type === "revert" ? onRevert(id) : onReconcile(id));
      setNotice(error ?? (type === "revert" ? `Deployment #${id} rolled back.` : "Publication reconciled. Inspect the refreshed verification evidence."));
      setConfirmRevert(null);
    } catch (error) { setNotice(friendlyError(error, "Could not complete this deployment action. Please try again.")); }
    finally { setActing(false); }
  }
  const visible = deployments.filter((deployment) => matchesFilter(deployment, filter)).sort((a, b) => b.created_at.localeCompare(a.created_at) || b.id - a.id);
  const selected = visible.find((deployment) => deployment.id === selection) ?? visible[0];
  const counts = Object.fromEntries(filters.map((option) => [option, deployments.filter((deployment) => matchesFilter(deployment, option)).length]));
  const verification = selected?.verification;
  const verifiedState = verificationStates[verification?.status ?? "insufficient_evidence"];
  const effectiveTone: Tone = selected?.status === "applied" ? verifiedState.tone : "neutral";
  const callout = selected?.status === "rolled_back" ? "This policy has been rolled back. Evidence below belongs to the earlier deployment."
    : selected?.status === "publishing" ? "Publication is unresolved. Reconcile the deployment before verifying or reverting."
    : selected?.status === "failed" ? "Publication failed. This deployment is not active."
    : verification?.summary ?? "Awaiting traffic under this policy revision.";
  const colors = { emerald: "border-[#22c55e]/25 bg-[#22c55e]/5 text-[#bbf7d0]", red: "border-[#ef4444]/25 bg-[#ef4444]/5 text-[#fca5a5]", amber: "border-[#f59e0b]/25 bg-[#f59e0b]/5 text-[#fcd34d]", neutral: "border-[#242424] bg-[#0b0b0b] text-[#b3b3b3]", sky: "border-[#242424] bg-[#0b0b0b] text-[#b3b3b3]" };

  return <DashboardBand className="dashboard-detail flex-1">
    <section className={queuePane} aria-labelledby="deployment-history">
      <h2 id="deployment-history" className={sectionTitle}>Deployments</h2>
      <FilterPills label="Filter deployments" options={filters} value={filter} onChange={(next) => { setFilter(next); setConfirmRevert(null); }} counts={counts} />
      <div className="min-w-0 space-y-2 lg:max-h-[calc(100dvh-210px)] lg:overflow-y-auto">
        {visible.map((deployment) => <button type="button" key={deployment.id} aria-pressed={selected?.id === deployment.id}
          onClick={() => { setSelection(deployment.id); setConfirmRevert(null); setNotice(""); }}
          className={`w-full min-w-0 space-y-2 rounded-md border p-4 text-left transition-colors duration-150 motion-reduce:transition-none ${selected?.id === deployment.id ? "border-[#3a3a3a] bg-[#121212]" : "border-[#242424] hover:border-[#3a3a3a]"}`}>
          <div className="flex min-w-0 items-center justify-between gap-2 text-xs text-[#737373]"><span>#{deployment.id}</span><time dateTime={deployment.created_at}>{relativeTime(deployment.created_at)}</time></div>
          <p className="line-clamp-2 text-[14px] font-medium text-[#f2f2f2]">{deployment.summary}</p>
          <div className="flex min-w-0 flex-wrap gap-2"><StatusPill tone={statuses[deployment.status].tone}>{statuses[deployment.status].label}</StatusPill><VerificationPill deployment={deployment} /></div>
        </button>)}
        {!visible.length && <p className="py-4 text-[13px] text-[#8a8a8a]">No deployments match this filter.</p>}
      </div>
    </section>
    <section className={detailPane} aria-label="Deployment detail">
      {notice && <p role="status" className="rounded-md border border-[#242424] p-3.5 text-[13px] text-[#b3b3b3]">{notice}</p>}
      {selected ? <div key={selected.id} className="min-w-0 space-y-6">
        <header className="min-w-0 space-y-3">
          <div className="flex flex-wrap items-center gap-2"><span className="text-xs text-[#737373]">Deployment #{selected.id}</span><StatusPill tone={statuses[selected.status].tone}>{statuses[selected.status].label}</StatusPill><VerificationPill deployment={selected} /></div>
          <h2 className="text-[18px] font-medium text-[#f5f5f5]">{selected.summary}</h2>
          <div className="flex min-w-0 flex-wrap gap-x-5 gap-y-2 text-xs text-[#8a8a8a]">
            <span>Proposed by {formatAuthor(selected.proposed_by)}</span><span>Approved by {formatAuthor(selected.approved_by)}</span>
            {selected.effective_policy_revision && <span>Revision <code className="font-mono text-[#d4d4d4]" title={selected.effective_policy_revision}>{selected.effective_policy_revision.slice(0, 8)}</code></span>}
          </div>
          <div className="flex flex-wrap gap-2">
            {selected.status === "applied" && (confirmRevert === selected.id ? <>
              <p className="basis-full text-[13px] text-[#b3b3b3]">Restore the policy state from before this deployment?</p>
              <button type="button" className={primaryAction} disabled={acting} onClick={() => void act(selected.id, "revert")}>Confirm Revert</button>
              <button type="button" className={darkAction} onClick={() => setConfirmRevert(null)}>Cancel</button>
            </> : <button type="button" className={darkAction} onClick={() => setConfirmRevert(selected.id)}>Revert Policy</button>)}
            {selected.status === "publishing" && <button type="button" className={darkAction} disabled={acting} onClick={() => void act(selected.id, "reconcile")}>Reconcile Now</button>}
          </div>
        </header>
        <section className="min-w-0 space-y-4">
          <h3 className={sectionTitle}>Post-Deploy Verification</h3>
          <p className={`rounded-md border p-4 text-[13px] leading-relaxed ${colors[effectiveTone]}`}>{callout}</p>
          <div className="grid min-w-0 grid-cols-2 gap-3 xl:grid-cols-4">
            {[
              ["Observed Calls", verification?.post_deploy_calls_observed ?? 0], ["Matched Revision", verification?.matching_revision_calls ?? 0],
              ["Blocked as Expected", verification?.blocked_count ?? 0],
              ["Unexpected", (verification?.unexpected_allows ?? 0) + (verification?.unexpected_blocks ?? 0) + (verification?.mismatched_blocks ?? 0) + (verification?.out_of_scope_discrepancies ?? 0)],
            ].map(([label, value]) => <div key={label} className="min-w-0 rounded-md border border-[#242424] bg-[#0b0b0b] p-3.5">
              <p className="text-xs text-[#8a8a8a]">{label}</p><p className="mt-2 font-mono text-xl tabular-nums text-[#e5e5e5]">{value}</p>
            </div>)}
          </div>
          <h4 className="text-[14px] font-medium text-[#e5e5e5]">Observed Live Evidence</h4>
          <ul className="max-h-[360px] min-w-0 divide-y divide-[#242424] overflow-y-auto">
            {verification?.evidence.map((item) => <li key={item.call_id} className="min-w-0 space-y-2 py-3.5">
              <p className="text-[13px] font-medium text-[#e5e5e5]">{formatToolName(item.tool_name)}</p>
              <div className="flex min-w-0 flex-wrap items-center gap-2 text-xs text-[#8a8a8a]">Expected <DecisionPill decision={item.expected_decision} /><span className="ml-2">Observed</span><DecisionPill decision={item.observed_decision} /></div>
              <p className="text-[13px] text-[#9ca3af]">{outcomes[item.outcome] ?? formatToolName(item.outcome)}</p>
            </li>)}
            {!verification?.evidence.length && <li className="py-3 text-[13px] text-[#8a8a8a]">No live evidence has been recorded for this deployment.</li>}
          </ul>
          {verification?.truncated && <p className="text-xs text-[#f59e0b]">Evidence is a bounded sample of observed calls.</p>}
        </section>
        <section className="min-w-0 space-y-4">
          <h3 className={sectionTitle}>Deployed Change</h3>
          <div className="grid min-w-0 grid-cols-1 gap-4 xl:grid-cols-2">
            <div className="min-w-0 space-y-3"><h4 className="text-xs font-medium text-[#8a8a8a]">Before</h4>{selected.before_snapshot_json.map((op, index) => <OpCard key={index} op={op} />)}{!selected.before_snapshot_json.length && <p className="text-[13px] text-[#737373]">No earlier snapshot recorded.</p>}</div>
            <div className="min-w-0 space-y-3"><h4 className="text-xs font-medium text-[#8a8a8a]">After</h4>{selected.ops_json.map((op, index) => <OpCard key={index} op={op} />)}</div>
          </div>
          <JsonDisclosure value={{ before: selected.before_snapshot_json, after: selected.ops_json }} />
        </section>
      </div> : <p className="text-[14px] text-[#8a8a8a]">Choose a deployment to inspect its changes and verification.</p>}
    </section>
  </DashboardBand>;
}
