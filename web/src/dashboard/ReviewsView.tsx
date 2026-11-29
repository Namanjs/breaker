import { useEffect, useState } from "react";
import { DashboardBand, FilterPills, formatAuthor, friendlyError, relativeTime, SearchInput, StatusPill, type ReviewFilter, type Tone } from "./layout";
import { detailPane, ImpactStats, JsonDisclosure, OpCard, primaryAction, queuePane, ReplayList, sectionTitle } from "./workflow";
import type { PolicyReview } from "./types";

const filters = ["All", "Pending", "Approved", "History"] as const;
const statusTone: Record<PolicyReview["status"], Tone> = { pending: "amber", publishing: "sky", approved: "emerald", superseded: "neutral", rejected: "neutral" };
const statusRank = { pending: 0, publishing: 0, approved: 1, superseded: 2, rejected: 2 };
const statusLabel = (status: string) => status.charAt(0).toUpperCase() + status.slice(1);
const matchesFilter = (review: PolicyReview, filter: ReviewFilter) => filter === "All" ||
  (filter === "Pending" ? review.status === "pending" || review.status === "publishing"
    : filter === "Approved" ? review.status === "approved" : review.status === "superseded" || review.status === "rejected");

export function ReviewsView({ reviews, filter, onFilterChange, initialReview, onApprove }: {
  reviews: PolicyReview[];
  filter: ReviewFilter;
  onFilterChange: (filter: ReviewFilter) => void;
  initialReview: number | null;
  onApprove: (id: number) => void | Promise<void>;
}) {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const updateTime = () => setNow(Date.now());
    const interval = window.setInterval(updateTime, 15_000);
    window.addEventListener("focus", updateTime);
    return () => { window.clearInterval(interval); window.removeEventListener("focus", updateTime); };
  }, []);
  const [query, setQuery] = useState("");
  const [selection, setSelection] = useState<number | null>(initialReview);
  const [notice, setNotice] = useState("");
  const [acting, setActing] = useState(false);
  async function approve(id: number) {
    if (acting) return;
    setActing(true); setNotice("");
    try {
      await onApprove(id);
      setNotice(`Review #${id} published. Inspect Deployments to verify live traffic.`);
    } catch (error) { setNotice(friendlyError(error, "Could not approve this review right now. Please try again.")); }
    finally { setActing(false); }
  }
  const term = query.trim().toLowerCase();
  const visible = reviews.filter((review) => matchesFilter(review, filter) &&
    (!term || [review.summary, review.prompt, formatAuthor(review.proposed_by), String(review.id), ...review.ops_json.map((op) => op.feature_name)].some((text) => text.toLowerCase().includes(term))))
    .sort((a, b) => statusRank[a.status] - statusRank[b.status] || b.created_at.localeCompare(a.created_at) || b.id - a.id);
  const selected = visible.find((review) => review.id === selection) ?? visible[0];
  const counts = Object.fromEntries(filters.map((option) => [option, reviews.filter((review) => matchesFilter(review, option)).length]));

  return <DashboardBand className="dashboard-detail flex-1">
    <section className={queuePane} aria-labelledby="review-queue">
      <h2 id="review-queue" className={sectionTitle}>Review Queue</h2>
      <SearchInput label="Search reviews" placeholder="Search reviews, authors, flags…" value={query} onChange={setQuery} />
      <FilterPills label="Filter reviews" options={filters} value={filter} onChange={onFilterChange} counts={counts} />
      <div className="min-w-0 space-y-2 lg:max-h-[calc(100dvh-270px)] lg:overflow-y-auto">
        {visible.map((review) => <button type="button" key={review.id} aria-pressed={selected?.id === review.id}
          onClick={() => setSelection(review.id)}
          className={`w-full min-w-0 space-y-2 rounded-md border p-4 text-left transition-colors duration-150 motion-reduce:transition-none ${selected?.id === review.id ? "border-[#3a3a3a] bg-[#121212]" : "border-[#242424] bg-breaker hover:border-[#3a3a3a]"}`}>
          <div className="flex min-w-0 flex-wrap items-center justify-between gap-2">
            <StatusPill tone={statusTone[review.status]}>{statusLabel(review.status)}</StatusPill>
            <time dateTime={review.created_at} title={`Created ${new Date(review.created_at).toLocaleString()}`} className="text-xs text-[#737373]">{relativeTime(review.created_at, now)}</time>
          </div>
          <p className="line-clamp-2 text-[14px] font-medium text-[#f2f2f2]">{review.summary}</p>
          <p className="truncate text-xs text-[#8a8a8a]" title={formatAuthor(review.proposed_by)}>Proposed by {formatAuthor(review.proposed_by)}</p>
          <p className="text-xs text-[#9ca3af]">{review.report_json.blocked_count} blocked, {review.report_json.cancelled_followups_count} cancelled</p>
        </button>)}
        {!visible.length && <p className="py-4 text-[13px] text-[#8a8a8a]">No reviews match this search and filter.</p>}
      </div>
    </section>
    <section className={detailPane} aria-label="Review detail">
      {notice && <p role="status" className="rounded-md border border-[#242424] p-3.5 text-[13px] text-[#b3b3b3]">{notice}</p>}
      {selected ? <div key={selected.id} className="min-w-0 space-y-6">
        <header className="min-w-0 space-y-3">
          <div className="flex flex-wrap items-center gap-2"><span className="text-xs text-[#737373]">Review #{selected.id}</span><StatusPill tone={statusTone[selected.status]}>{statusLabel(selected.status)}</StatusPill></div>
          <h2 className="text-[18px] font-medium text-[#f5f5f5]">{selected.summary}</h2>
          <p className="text-[14px] leading-relaxed text-[#a3a3a3]">{selected.prompt}</p>
          <div className="flex flex-wrap gap-x-5 gap-y-1 text-xs text-[#8a8a8a]">
            <span>Proposed by {formatAuthor(selected.proposed_by)}</span>{selected.reviewed_by?.trim() && <span>Reviewed by {selected.reviewed_by.trim()}</span>}
          </div>
        </header>
        {selected.status === "pending" && <div className="space-y-3 rounded-md border border-[#242424] bg-[#0b0b0b] p-4">
          <p className="text-[13px] leading-relaxed text-[#b3b3b3]">Two-person review required before publishing to Flagsmith</p>
          <p className="text-xs text-[#737373]">Approval publishes this exact review to Flagsmith using your authenticated operator identity.</p>
          <div className="flex flex-wrap gap-2">
            <button type="button" className={primaryAction} disabled={acting} onClick={() => void approve(selected.id)}>Approve &amp; Publish</button>
          </div>
        </div>}
        <section className="min-w-0 space-y-3"><h3 className={sectionTitle}>Proposed Flagsmith Changes</h3>
          {selected.ops_json.map((op, index) => <OpCard key={index} op={op} />)}
        </section>
        <section className="min-w-0 space-y-4"><h3 className={sectionTitle}>Simulated Blast Radius</h3>
          <ImpactStats report={selected.report_json} /><ReplayList key={selected.id} report={selected.report_json} />
        </section>
        <JsonDisclosure label="Audit Fingerprints" value={{ baseline_env_revision: selected.baseline_env_revision, trace_fingerprint: selected.trace_fingerprint, report_hash: selected.report_hash, reviewed_call_count: selected.reviewed_call_ids.length }} />
      </div> : <p className="text-[14px] text-[#8a8a8a]">Choose a review from the queue to inspect its proposed change and impact.</p>}
    </section>
  </DashboardBand>;
}
