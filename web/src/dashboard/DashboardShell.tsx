import {
  ChevronRight,
  ClipboardCheck,
  FilePenLine,
  GitBranch,
  LayoutDashboard,
  PanelLeftClose,
  PanelLeftOpen,
  Plus,
  RefreshCw,
  SlidersHorizontal,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState, type MouseEventHandler } from "react";
import { BreakerMark } from "../components/BreakerMark";
import { connectedFlags, Crosshair, friendlyError, iconProps, type PolicyFilter, type ReviewFilter, type ViewFilters } from "./layout";
import { OverviewView } from "./OverviewView";
import { PoliciesView } from "./PoliciesView";
import { DraftPolicyView } from "./DraftPolicyView";
import { ReviewsView } from "./ReviewsView";
import { DeploymentsView } from "./DeploymentsView";
import { apiClient, type DraftResult } from "./api";
import { darkAction, primaryAction } from "./workflow";
import type { DeploymentWithVerification, DeploymentVerification, DryRunReport, EnvironmentSummary, PolicyOp, PolicyReview, RunWithCalls } from "./types";

const views = {
  Overview: {
    icon: LayoutDashboard,
    subtitle: "Live tool calls and policy status",
  },
  "Draft Policy": {
    icon: FilePenLine,
    subtitle: "Simulate Flagsmith guardrails before publishing",
  },
  Policies: {
    icon: SlidersHorizontal,
    subtitle: "Synced Flagsmith flags and active rules",
  },
  Reviews: {
    icon: ClipboardCheck,
    subtitle: "Two-person policy approvals and diffs",
  },
  Deployments: {
    icon: GitBranch,
    subtitle: "Live verification, reconciliation, and revert",
  },
};

type View = keyof typeof views;

const viewPaths: Record<View, string> = {
  Overview: "/dashboard/overview",
  "Draft Policy": "/dashboard/draft",
  Policies: "/dashboard/policies",
  Reviews: "/dashboard/reviews",
  Deployments: "/dashboard/deployments",
};

function viewFromPath(pathname: string): View {
  const normalized = pathname.replace(/\/+$/, "") || "/";
  if (normalized === "/dashboard/draft") return "Draft Policy";
  if (normalized === "/dashboard/policies") return "Policies";
  if (normalized === "/dashboard/reviews") return "Reviews";
  if (normalized === "/dashboard/deployments") return "Deployments";
  return "Overview";
}

const viewNames = Object.keys(views) as View[];
const press = "transition-[background-color,border-color,color,scale] duration-150 ease-out motion-reduce:transition-none motion-reduce:active:scale-100";
const iconButton = `inline-grid size-8 shrink-0 place-items-center rounded-md border active:scale-[0.98] ${press}`;
const quietButton = `${iconButton} border-transparent text-[#888] hover:border-[#262626] hover:bg-[#111] hover:text-[#e5e5e5]`;

export function DashboardShell({ onNavigate }: { onNavigate: MouseEventHandler<HTMLAnchorElement> }) {
  const [activeView, setActiveView] = useState<View>(() => viewFromPath(window.location.pathname));
  const [draftFlag, setDraftFlag] = useState<string | null>(null);
  const [draftVersion, setDraftVersion] = useState(0);
  const [policyFilter, setPolicyFilter] = useState<PolicyFilter>("All");
  const [reviewFilter, setReviewFilter] = useState<ReviewFilter>("All");
  const [data, setData] = useState<{ env: EnvironmentSummary; runs: RunWithCalls[]; reviews: PolicyReview[]; deployments: DeploymentWithVerification[] } | null>(null);
  const [token, setToken] = useState(() => sessionStorage.getItem("breaker-operator-token") ?? "");
  const [tokenInput, setTokenInput] = useState(token);
  const [tokenOpen, setTokenOpen] = useState(false);
  const [connectionError, setConnectionError] = useState("");
  const [loading, setLoading] = useState(false);
  const request = useMemo(() => apiClient(token), [token]);
  const refresh = useCallback(async (signal?: AbortSignal) => {
    setLoading(true);
    try {
      const [env, runs, reviews, deployments] = await Promise.all([
        request<EnvironmentSummary>("/api/flagsmith/state", undefined, signal),
        request<RunWithCalls[] | null>("/api/traces", undefined, signal),
        request<PolicyReview[] | null>("/api/reviews", undefined, signal),
        request<DeploymentWithVerification[] | null>("/api/deployments", undefined, signal),
      ]);
      const verified = await Promise.all((deployments ?? []).map(async (deployment) => ({
        ...deployment,
        verification: deployment.status === "applied" || deployment.status === "rolled_back"
          ? await request<DeploymentVerification>(`/api/deployments/${deployment.id}/verify`, undefined, signal) : undefined,
      })));
      if (!signal?.aborted) { setData({ env, runs: runs ?? [], reviews: reviews ?? [], deployments: verified }); setConnectionError(""); }
    } catch (error) {
      if (!signal?.aborted) setConnectionError(friendlyError(error, "Unable to connect to the Breaker backend."));
    } finally { if (!signal?.aborted) setLoading(false); }
  }, [request]);
  useEffect(() => {
    const controller = new AbortController();
    void refresh(controller.signal);
    return () => controller.abort();
  }, [refresh]);
  const simulate = useCallback((ops: PolicyOp[], signal: AbortSignal) => request<DryRunReport>("/api/dry-run", { ops }, signal), [request]);
  const draft = useCallback((prompt: string, signal: AbortSignal) => request<DraftResult>("/api/assistant/draft", { prompt, preview_only: true }, signal), [request]);
  const [selectedReview, setSelectedReview] = useState<number | null>(null);
  const drawer = useRef<HTMLDialogElement>(null);
  const { subtitle } = views[activeView];

  useEffect(() => {
    const desktop = window.matchMedia("(min-width: 64rem)");
    const closeOnDesktop = () => {
      if (desktop.matches) drawer.current?.close();
    };
    desktop.addEventListener("change", closeOnDesktop);
    return () => desktop.removeEventListener("change", closeOnDesktop);
  }, []);

  useEffect(() => {
    const syncFromLocation = () => {
      setActiveView(viewFromPath(window.location.pathname));
      drawer.current?.close();
    };
    window.addEventListener("popstate", syncFromLocation);
    return () => window.removeEventListener("popstate", syncFromLocation);
  }, []);

  function connectToken(next: string) {
    if (next) sessionStorage.setItem("breaker-operator-token", next);
    else sessionStorage.removeItem("breaker-operator-token");
    setTokenInput(next);
    if (next !== token) { setData(null); setDraftFlag(null); }
    setToken(next);
    setTokenOpen(false);
    if (next === token) void refresh();
  }

  function selectView(view: View, filters: ViewFilters = {}, flag: string | null = null, resetDraft = false) {
    if (view === "Policies") setPolicyFilter("All");
    if (view === "Reviews") { setReviewFilter(filters.reviewFilter ?? "All"); setSelectedReview(null); }
    if (view === "Draft Policy" && (flag !== null || resetDraft)) {
      setDraftFlag(flag);
      setDraftVersion((version) => version + 1);
    }
    setActiveView(view);
    drawer.current?.close();
    const nextPath = viewPaths[view];
    const currentPath = window.location.pathname.replace(/\/+$/, "") || "/";
    const keepRootOverview = view === "Overview" && currentPath === "/dashboard";
    if (currentPath !== nextPath && !keepRootOverview) {
      window.history.pushState(null, "", nextPath);
    }
  }

  async function submitDraft(prompt: string, ops: PolicyOp[], _report: DryRunReport) {
    const result = await request<{ review: PolicyReview; dry_run: DryRunReport }>("/api/reviews", {
      prompt, summary: prompt, rationale: "Operator-reviewed rule configuration.", ops,
    });
    setData((current) => current ? { ...current, reviews: [result.review, ...current.reviews.filter((item) => item.id !== result.review.id)] } : current);
    return result.review.id;
  }

  async function approveReview(id: number) {
    await request(`/api/reviews/${id}/approve`, {});
    await refresh();
  }

  async function deploymentAction(id: number, type: "revert" | "reconcile") {
    try {
      await request(type === "revert" ? `/api/policies/${id}/revert` : `/api/deployments/${id}/reconcile`, {});
      await refresh();
      return null;
    } catch (error) { return friendlyError(error, "The deployment action could not be completed."); }
  }

  function sidebar(mobile: boolean) {
    return (
      <div className={`flex w-full flex-col bg-breaker ${mobile ? "h-full" : "sticky top-0 h-dvh"}`}>
        <div className="flex h-16 shrink-0 items-center justify-between border-b border-[#242424] px-3.5">
          <a href="/" onClick={onNavigate} className="inline-flex items-center gap-2 text-[17px] leading-none font-bold tracking-[-0.03em] text-white">
            <BreakerMark size={24} />
            breaker
          </a>
          {mobile && (
            <button type="button" className={quietButton} aria-label="Close sidebar" onClick={() => drawer.current?.close()}>
              <PanelLeftClose {...iconProps} />
            </button>
          )}
        </div>

        <nav className="flex min-h-0 flex-1 flex-col gap-1 overflow-y-auto p-3" aria-label="Dashboard views">
          {viewNames.map((view) => {
            const { icon: Icon } = views[view];
            const selected = activeView === view;
            return (
              <button
                type="button"
                key={view}
                aria-pressed={selected}
                onClick={() => selectView(view)}
                className={`flex w-full shrink-0 items-center gap-2.5 rounded-lg border px-3 py-2.5 text-left active:scale-[0.99] ${press} ${selected
                  ? "border-[#242424] bg-[#141414] text-[#f2f2f2]"
                  : "border-transparent text-[#9ca3af] hover:bg-white/[0.03] hover:text-[#f2f2f2]"
                }`}
              >
                <Icon {...iconProps} className="shrink-0" />
                <span className="min-w-0 flex-1 truncate text-[13.5px] font-medium">{view}</span>
                {selected && <ChevronRight {...iconProps} size={14} className="shrink-0 text-[#737373]" />}
              </button>
            );
          })}
        </nav>

        <footer className="shrink-0 border-t border-[#242424]">
          <div className="px-4 py-3">
            <div className="flex items-center gap-2">
              <span className="size-1.5 rounded-full bg-[#38bdf8]" aria-hidden="true" />
              <span className="text-xs font-medium text-[#d4d4d4]">Flagsmith</span>
              <span className="ml-auto text-xs text-[#38bdf8]">{loading ? "Syncing" : connectionError ? "Unavailable" : data ? "Live" : "Connecting"}</span>
            </div>
            <p className="mt-1 pl-3.5 text-xs text-[#9ca3af]">{data ? `${connectedFlags(data.env).length} flags synced` : "Awaiting backend connection"}</p>
          </div>
          <div className="border-t border-[#242424] p-2">
            <button type="button" onClick={() => { setTokenInput(token); setTokenOpen(!tokenOpen); drawer.current?.close(); }} className={`flex w-full items-center gap-2 rounded-lg border border-transparent px-2 py-1.5 text-left hover:border-[#262626] hover:bg-[#111] active:scale-[0.99] ${press}`}>
              <span className="grid size-7 shrink-0 place-items-center rounded-md border border-[#262626] bg-[#111] text-xs text-[#888]">OP</span>
              <span className="flex min-w-0 flex-1 flex-col">
                <span className="truncate text-[13px] font-medium text-[#f2f2f2]">{token ? "Token configured" : "No operator token"}</span>
                <span className="text-xs text-[#8a8a8a]">Configure access</span>
              </span>
              <ChevronRight {...iconProps} size={14} className="shrink-0 text-[#737373]" />
            </button>
          </div>
        </footer>
      </div>
    );
  }

  return (
    <div className="dashboard-shell grid min-h-dvh bg-breaker font-sans lg:grid-cols-[248px_minmax(0,1fr)]">
      <aside className="hidden border-r border-[#242424] lg:block" aria-label="Dashboard sidebar">
        {sidebar(false)}
      </aside>
      <dialog
        ref={drawer}
        id="dashboard-drawer"
        aria-label="Dashboard sidebar"
        className="dashboard-drawer fixed inset-y-0 left-0 m-0 h-dvh max-h-none w-[min(280px,calc(100vw-32px))] max-w-none border-r border-[#242424] bg-breaker text-foreground lg:hidden"
        onClick={(event) => {
          if (event.target === event.currentTarget) event.currentTarget.close();
        }}
      >
        {sidebar(true)}
      </dialog>

      <div className="flex min-w-0 flex-col">
        <header className="relative flex h-16 shrink-0 items-center gap-2 border-b border-[#242424] px-4 sm:gap-4 sm:px-7">
          <button
            type="button"
            aria-label="Open sidebar"
            aria-haspopup="dialog"
            aria-controls="dashboard-drawer"
            onClick={() => drawer.current?.showModal()}
            className={`${quietButton} lg:hidden`}
          >
            <PanelLeftOpen {...iconProps} />
          </button>
          <div className="flex min-w-0 flex-1 items-center gap-2">
            <h1 className="min-w-0 truncate text-[15px] font-medium text-[#f2f2f2]">{activeView}</h1>
            <span aria-hidden="true" className="hidden h-3.5 w-px shrink-0 bg-[#262626] sm:inline-block" />
            <span className="hidden truncate text-[13px] text-[#9ca3af] sm:inline">{subtitle}</span>
          </div>
          <div className="flex shrink-0 items-center gap-2">
            <button
              type="button"
              aria-label="Refresh"
              onClick={() => void refresh()} disabled={loading}
              className={`${iconButton} border-[#262626] bg-[#0d0d0d] text-[#aaa] hover:border-[#404040] hover:bg-[#141414] hover:text-[#e5e5e5] active:bg-[#0a0a0a]`}
            >
              <RefreshCw {...iconProps} />
            </button>
            {activeView !== "Draft Policy" && (
              <button
                type="button"
                onClick={() => selectView("Draft Policy", {}, null, true)}
                className={`inline-flex h-8 items-center gap-1.5 rounded-md border border-[#323232] bg-[#141414] px-2.5 text-[12.5px] font-medium whitespace-nowrap text-[#f2f2f2] hover:border-[#4a4a4a] hover:bg-[#1c1c1c] active:scale-[0.98] active:bg-[#101010] ${press}`}
              >
                <Plus {...iconProps} size={13} className="text-[#a3a3a3]" />
                Draft policy
              </button>
            )}
          </div>
          <Crosshair className="dashboard-joint-bottom hidden lg:block" />
        </header>
        <main data-review-filter={activeView === "Reviews" ? reviewFilter : undefined} className="flex min-w-0 flex-1 flex-col" aria-label={`${activeView} workspace`}>
          {tokenOpen && <form className="flex min-w-0 flex-wrap items-center gap-3 border-b border-[#242424] p-4" onSubmit={(event) => {
            event.preventDefault();
            connectToken(tokenInput.trim());
          }}>
            <label className="text-xs text-[#9ca3af]" htmlFor="operator-token">Operator bearer token</label>
            <input id="operator-token" type="password" autoComplete="off" value={tokenInput} onChange={(event) => setTokenInput(event.target.value)} className="min-w-[200px] max-w-md flex-1 rounded-md border border-[#303030] bg-[#111] p-2 text-[13px]" />
            <div className="flex min-w-0 flex-wrap items-center gap-2">
              <button type="submit" className={`${primaryAction} h-9 shrink-0 whitespace-nowrap px-3.5`}>Connect</button>
              <button type="button" className={`${darkAction} h-9 shrink-0 whitespace-nowrap`} onClick={() => { setTokenInput(token); setTokenOpen(false); }}>Cancel</button>
              {token && <button type="button" className={`${darkAction} h-9 shrink-0 whitespace-nowrap`} onClick={() => connectToken("")}>Clear</button>}
            </div>
            <p className="basis-full text-xs text-[#737373]">Use an author token to draft and submit. Switch to an approver token to publish. Leave empty only when the backend runs in open mode.</p>
          </form>}
          {connectionError && <p role="alert" className="border-b border-[#ef4444]/30 p-4 text-[13px] text-[#fca5a5]">{connectionError} <button type="button" className="underline" onClick={() => setTokenOpen(true)}>Configure operator access</button></p>}
          {!data && <p role="status" className="p-7 text-[14px] text-[#9ca3af]">{loading ? "Connecting to the Breaker backend…" : "Connect to the backend to inspect live policies and traces."}</p>}
          {data && activeView === "Overview" && <OverviewView runs={data.runs} env={data.env} reviews={data.reviews} deployments={data.deployments} onSelectView={selectView} />}
          {data && activeView === "Policies" && <PoliciesView env={data.env} filter={policyFilter} onFilterChange={setPolicyFilter} onDraftForFlag={(flag) => selectView("Draft Policy", {}, flag)} />}
          {data && (
            <div hidden={activeView !== "Draft Policy"} className={activeView === "Draft Policy" ? "flex flex-1 flex-col" : undefined}>
              <DraftPolicyView key={draftVersion} initialFlag={draftFlag} active={activeView === "Draft Policy"} env={data.env} runs={data.runs} onSubmit={submitDraft} onSimulate={simulate} onDraft={draft}
                onViewReviews={(id) => { setDraftFlag(null); setDraftVersion((version) => version + 1); selectView("Reviews"); setSelectedReview(id); }} />
            </div>
          )}
          {data && activeView === "Reviews" && (
            <ReviewsView key={selectedReview ?? "queue"} reviews={data.reviews} filter={reviewFilter} onFilterChange={setReviewFilter} initialReview={selectedReview}
              onApprove={approveReview} />
          )}
          {data && activeView === "Deployments" && (
            <DeploymentsView deployments={data.deployments} onRevert={(id) => deploymentAction(id, "revert")} onReconcile={(id) => deploymentAction(id, "reconcile")} />
          )}
        </main>
      </div>
    </div>
  );
}
