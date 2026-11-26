import { useState, type RefObject } from 'react'
import type { Deployment, Draft, DryRun, PolicyOp } from './api'
import type { Incident } from './Activity'
import { Badge, Decision, money, Time } from './ui'

export const prompts = [
  'Cap standard refunds at $50, keep VIPs at $250',
  'Disable issue_refund globally as an emergency kill switch',
]

export type Pending = 'draft' | 'apply' | 'revert' | 'reset' | 'batch' | null
export type Feedback = {
  message: string
  tone: 'green' | 'amber' | 'red'
  action: NonNullable<Pending>
}

export function ActionFeedback({ feedback }: { feedback: Feedback | null }) {
  return feedback && (
    <p className={`feedback ${feedback.tone}`} role={feedback.tone === 'red' ? 'alert' : 'status'}>{feedback.message}</p>
  )
}

const operations: Record<PolicyOp['type'], string> = {
  upsert_segment_override: 'UPSERT OVERRIDE',
  set_environment_default: 'SET DEFAULT',
  remove_segment_override: 'REMOVE OVERRIDE',
}

function DryRunPreview({ report }: { report: DryRun }) {
  const [all, setAll] = useState(false)
  const rows = all ? report.items : report.items.filter(item => item.before_decision !== item.after_decision)

  return (
    <section className="dry-run">
      <header className="section-heading">
        <h3>Dry Run</h3>
        <span className="muted">Flagsmith Offline Engine</span>
      </header>
      <dl className="metrics">
        <div><dt>Blocked</dt><dd className="mono red">{report.blocked_count}</dd></div>
        <div><dt>Cancelled follow-ups</dt><dd className="mono amber">{report.cancelled_followups_count}</dd></div>
        <div><dt>Preserved</dt><dd className="mono green">{report.preserved_count}</dd></div>
      </dl>
      <div className="filter" aria-label="Replay filter">
        <button className="button-small" aria-pressed={!all} onClick={() => setAll(false)}>Changed only</button>
        <button className="button-small" aria-pressed={all} onClick={() => setAll(true)}>All calls ({report.total_calls})</button>
      </div>
      <div className="replay-table" tabIndex={0} aria-label="Replayed calls">
        {rows.length ? (
          <table>
            <thead><tr>
              <th>Ticket</th><th>Step</th><th>Tool</th><th>Tier &amp; amount</th>
              <th>Before → After</th><th>Segment</th><th>Reason</th>
            </tr></thead>
            <tbody>{rows.map(item => (
              <tr key={item.call_id} data-cancelled={item.after_decision === 'CANCELLED_DOWNSTREAM'}>
                <td><code>{item.ticket_id}</code></td>
                <td className="mono">#{item.step_index}</td>
                <td><code>{item.tool_name}</code></td>
                <td><span className={item.customer_tier === 'vip' ? 'sky' : 'muted'}>{item.customer_tier.toUpperCase()}</span>
                  {item.tool_name === 'issue_refund' && <code className="table-line">{money(item.requested_amount)}</code>}
                </td>
                <td><div className="decision-pair"><Decision value={item.before_decision} /><Decision value={item.after_decision} /></div></td>
                <td><code>{item.before_segment && item.before_segment !== item.after_segment && (
                  <span className="table-line muted">{item.before_segment} →</span>
                )}{item.after_segment || '—'}</code>
                  {item.matched_flag && <code className="table-line muted">{item.matched_flag}</code>}
                </td>
                <td>{item.reason || '—'}</td>
              </tr>
            ))}</tbody>
          </table>
        ) : <p className="empty">No call decisions changed.</p>}
      </div>
    </section>
  )
}

function ProposedChange({ draft, pending, onApply, onDiscard }: {
  draft: Draft
  pending: Pending
  onApply: () => void
  onDiscard: () => void
}) {
  return (
    <section className="right-section proposal">
      <h3>Proposed Flagsmith Change</h3>
      <p className="proposal-summary">{draft.proposal.summary}</p>
      <p className="muted">{draft.proposal.rationale}</p>
      <div className="operation-list">
        {draft.proposal.ops.map((op, index) => (
          <article className="operation" key={index}>
            <div className="operation-heading">
              <Badge>{operations[op.type]}</Badge>
              <code>{op.feature_name}</code>
            </div>
            <dl className="operation-properties">
              <div><dt>Segment</dt><dd><code>{op.segment_name ?? '—'}</code></dd></div>
              <div><dt>Priority</dt><dd className="mono">{op.priority}</dd></div>
              <div><dt>Enabled</dt><dd className={op.enabled ? 'green mono' : 'red mono'}>{String(op.enabled)}</dd></div>
            </dl>
            {op.remote_config != null && <pre aria-label="Remote config">{JSON.stringify(op.remote_config, null, 2)}</pre>}
          </article>
        ))}
      </div>
      <DryRunPreview report={draft.dry_run} />
      <div className="policy-actions">
        <button className="button-primary" disabled={pending !== null} onClick={onApply}>
          {pending === 'apply' ? 'Pushing to Flagsmith…' : 'Approve & Push to Flagsmith'}
        </button>
        <button disabled={pending !== null} onClick={onDiscard}>Discard Draft</button>
      </div>
    </section>
  )
}

export function Policy({ prompt, input, incident, draft, pending, feedback, deployments, deploymentError,
  onPrompt, onDetach, onDraft, onApply, onDiscard, onRevert }: {
  prompt: string
  input: RefObject<HTMLTextAreaElement | null>
  incident: Incident | null
  draft: Draft | null
  pending: Pending
  feedback: Feedback | null
  deployments?: Deployment[]
  deploymentError: string
  onPrompt: (value: string) => void
  onDetach: () => void
  onDraft: () => void
  onApply: () => void
  onDiscard: () => void
  onRevert: (id: number) => void
}) {
  const busy = pending !== null
  return (
    <aside className="policy panel" aria-labelledby="assistant-title">
      <section className="right-section assistant">
        <h2 id="assistant-title">Rule Assistant</h2>
        <form onSubmit={event => { event.preventDefault(); onDraft() }}>
          {incident && <div className="incident-chip">
            <span>Attached: <code>Call #{incident.step} · issue_refund{incident.amount === undefined ? '' : ` ${money(incident.amount)}`} · {incident.tier}</code></span>
            <button className="button-small" type="button" aria-label="Clear attached call" disabled={busy} onClick={onDetach}>×</button>
          </div>}
          <textarea ref={input} aria-label="Rule prompt" placeholder="e.g. Cap standard customer refunds at $50, keep VIPs at $250"
            value={prompt} maxLength={2000} disabled={busy} required onChange={event => onPrompt(event.target.value)} />
          <div className="prompt-suggestions" aria-label="Suggested prompts">
            {prompts.map(suggestion => (
              <button className="button-small" type="button" key={suggestion} disabled={busy} onClick={() => {
                onPrompt(suggestion)
                input.current?.focus()
              }}>{suggestion}</button>
            ))}
          </div>
          <button className="button-primary" type="submit" disabled={!prompt.trim() || busy}>
            {pending === 'draft' ? 'Drafting rule…' : 'Draft Rule'}
          </button>
        </form>
        {(feedback?.action === 'draft' || feedback?.action === 'apply') && <ActionFeedback feedback={feedback} />}
      </section>
      {draft && <ProposedChange draft={draft} pending={pending} onApply={onApply} onDiscard={onDiscard} />}
      <section className="right-section deployments">
        <h3>Recent Deployments</h3>
        {feedback?.action === 'revert' && <ActionFeedback feedback={feedback} />}
        {deploymentError && <p className="error" role="alert">{deploymentError}</p>}
        {!deploymentError && !deployments && <p className="muted">Loading deployments…</p>}
        {!deploymentError && deployments?.length === 0 && <p className="muted">No deployments yet.</p>}
        {deployments?.map(deployment => {
          const applied = deployment.status === 'applied'
          return (
            <article className="deployment" key={deployment.id}>
              <div className="deployment-heading">
                <Badge tone={applied ? 'green' : 'neutral'}>{applied ? 'Applied' : 'Reverted'}</Badge>
                <Time value={deployment.rolled_back_at ?? deployment.created_at} />
              </div>
              <h4>{deployment.summary}</h4>
              {deployment.what_if_summary_json?.summary_line && <p className="muted mono">{deployment.what_if_summary_json.summary_line}</p>}
              {applied && <button className="button-small revert-button" disabled={busy} onClick={() => onRevert(deployment.id)}>Revert</button>}
            </article>
          )
        })}
      </section>
    </aside>
  )
}
