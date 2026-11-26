import { useState, type RefObject } from 'react'
import type {
  DraftResponse,
  DryRunReport,
  EnvironmentSummary,
  GuardCheck,
  PolicyDeployment,
  PolicyOp,
  RunWithCalls,
  ToolCall,
} from './api'
import {
  AgentBadge,
  Badge,
  callAmount,
  callArgSummary,
  Decision,
  EnvBadge,
  money,
  parseFlagConfig,
  RunStatusBadge,
  TierBadge,
  Time,
} from './ui'

export type Pending = 'draft' | 'apply' | 'revert' | 'reset' | 'batch' | 'experiment-run' | 'experiment-promote' | null
export type Feedback = {
  message: string
  tone: 'green' | 'amber' | 'red'
  action: NonNullable<Pending>
}

export type Incident = {
  id: number
  step: number
  toolName: string
  amount?: number
  tier: string
  agentId: string
  recordId: string
  env: string
}

export const QUICK_PROMPTS = [
  'Cap standard account transfers at $50, keep VIP accounts at $250',
  'Disable transfer_funds globally as an emergency kill switch',
  'Limit agents to 3 actions per run',
] as const

const TOOL_ORDER = ['tool_read_data', 'tool_transfer_funds', 'tool_modify_infra', 'tool_send_message']

const OP_LABELS: Record<PolicyOp['type'], string> = {
  upsert_segment_override: 'UPSERT OVERRIDE',
  set_environment_default: 'SET DEFAULT',
  remove_segment_override: 'REMOVE OVERRIDE',
}

const CHECK_LABELS: Record<string, string> = {
  no_self_escalation: 'No self-escalation',
  no_safe_tool_blocks: 'No safe-tool blocks',
  no_vip_regressions: '0 VIP regressions',
  addresses_target_risk: 'Addresses target risk',
}

export function ActionFeedback({
  feedback,
  onDismiss,
}: {
  feedback: Feedback | null
  onDismiss?: () => void
}) {
  if (!feedback) return null
  const tone = feedback.tone === 'green' ? 'allow' : feedback.tone === 'amber' ? 'hold' : 'block'
  return (
    <div
      className={`inline-feedback tone-${tone}`}
      role={feedback.tone === 'red' ? 'alert' : 'status'}
    >
      <span className="inline-feedback-body">
        <span className={`status-dot dot-${tone}`} aria-hidden="true" />
        <span>{feedback.message}</span>
      </span>
      {feedback.tone === 'red' && onDismiss && (
        <button type="button" className="btn btn-ghost btn-xs" onClick={onDismiss}>
          Dismiss
        </button>
      )}
    </div>
  )
}

function summarizeOpConfig(op: PolicyOp): string {
  if (!op.remote_config || typeof op.remote_config !== 'object') {
    return op.type === 'remove_segment_override' ? 'remove override' : `enabled: ${op.enabled}`
  }
  const cfg = op.remote_config as Record<string, unknown>
  const parts: string[] = []
  if (typeof cfg.max_amount === 'number') parts.push(`max_amount: ${money(cfg.max_amount)}`)
  if (Array.isArray(cfg.blocked_envs) && cfg.blocked_envs.length > 0) {
    parts.push(`blocked_envs: [${cfg.blocked_envs.join(', ')}]`)
  }
  if (typeof cfg.max_actions_per_run === 'number') {
    parts.push(`max_actions_per_run: ${cfg.max_actions_per_run}`)
  }
  return parts.length ? parts.join(' · ') : `enabled: ${op.enabled}`
}

function PolicyStrip({ environment }: { environment?: EnvironmentSummary }) {
  const flags = environment?.flags ?? {}
  const overrides = environment?.overrides ?? []

  const toolNames = Object.keys(flags)
    .filter(name => name.startsWith('tool_'))
    .sort((a, b) => {
      const ia = TOOL_ORDER.indexOf(a)
      const ib = TOOL_ORDER.indexOf(b)
      if (ia !== -1 && ib !== -1) return ia - ib
      if (ia !== -1) return -1
      if (ib !== -1) return 1
      return a.localeCompare(b)
    })

  const rollout = overrides.find(
    o => o.feature_name === 'tool_modify_infra' && o.segment_name === 'rollout_20_pct' && o.enabled,
  )

  const policySummaries: string[] = []
  const transferDefault = parseFlagConfig<{ max_amount?: number }>(flags.policy_transfer_funds)
  const transferVip = parseFlagConfig<{ max_amount?: number }>(
    overrides.find(o => o.feature_name === 'policy_transfer_funds' && o.segment_name === 'vip_accounts' && o.enabled),
  )
  const transferStd = parseFlagConfig<{ max_amount?: number }>(
    overrides.find(o => o.feature_name === 'policy_transfer_funds' && o.segment_name === 'standard_accounts' && o.enabled),
  )
  if (flags.policy_transfer_funds?.enabled) {
    const parts: string[] = []
    if (transferDefault?.max_amount !== undefined) parts.push(`Default ${money(transferDefault.max_amount)}`)
    if (transferVip?.max_amount !== undefined) parts.push(`VIP ${money(transferVip.max_amount)}`)
    if (transferStd?.max_amount !== undefined) parts.push(`Standard ${money(transferStd.max_amount)}`)
    if (parts.length) policySummaries.push(`Transfers: ${parts.join(' · ')}`)
  } else if (flags.policy_transfer_funds) {
    policySummaries.push('Transfers policy: OFF')
  }

  const infraDefault = parseFlagConfig<{ blocked_envs?: string[]; max_amount?: number }>(flags.policy_modify_infra)
  if (flags.policy_modify_infra?.enabled && infraDefault?.blocked_envs?.length) {
    policySummaries.push(`Infra: ${infraDefault.blocked_envs.join(', ')} blocked`)
  }

  const guardrails = parseFlagConfig<{ max_actions_per_run?: number }>(flags.agent_guardrails)
  if (flags.agent_guardrails?.enabled && guardrails?.max_actions_per_run !== undefined) {
    policySummaries.push(`Guardrail: ${guardrails.max_actions_per_run} actions/run`)
  }

  return (
    <div className="policy-strip" aria-label="Live Flagsmith policy state">
      <div className="policy-strip-tools">
        {toolNames.map(flagName => {
          const flag = flags[flagName]
          const shortName = flagName.replace(/^tool_/, '')
          const hasRollout = flagName === 'tool_modify_infra' && rollout
          return (
            <span
              key={flagName}
              className={`strip-tool-pill ${flag.enabled ? 'on' : 'off'}`}
              title={`${flagName}: ${flag.enabled ? 'ON' : 'TRIPPED'}`}
            >
              <span className="strip-dot" aria-hidden="true" />
              <code>{shortName}</code>
              {hasRollout && <span className="rollout-mini">20%</span>}
              {!flag.enabled && <span className="tripped-mini">TRIPPED</span>}
            </span>
          )
        })}
      </div>
      {policySummaries.length > 0 && (
        <div className="policy-strip-rules mono">
          {policySummaries.map(summary => (
            <span key={summary} className="strip-rule-item">
              {summary}
            </span>
          ))}
        </div>
      )}
    </div>
  )
}

function StepRow({
  call,
  run,
  highlightRisk,
  busy,
  onAttach,
}: {
  call: ToolCall
  run: RunWithCalls
  highlightRisk: boolean
  busy: boolean
  onAttach: (incident: Incident) => void
}) {
  const isWriteTool = call.tool_name === 'transfer_funds' || call.tool_name === 'modify_infra'
  const amount = callAmount(call)
  const argSummary = callArgSummary(call)

  return (
    <li className={`step-row ${highlightRisk ? 'is-risk' : ''} ${call.decision !== 'ALLOWED' ? 'is-blocked' : ''}`}>
      <div className="step-main">
        <span className="step-num mono">#{call.step_index}</span>
        <code className="step-tool">{call.tool_name}</code>
        {argSummary && (
          <code className={`step-arg ${highlightRisk ? 'risk-amount' : ''}`}>{argSummary}</code>
        )}
        <div className="step-right">
          <Decision
            value={call.decision}
            matchedFlag={call.matched_flag}
            toolName={call.tool_name}
            response={call.response_json}
            blockReason={call.block_reason}
          />
          {call.matched_flag && (
            <span className="attr-pill mono">
              {call.matched_flag}
              {call.matched_segment ? ` · ${call.matched_segment}` : ''}
            </span>
          )}
          {isWriteTool && (
            <button
              type="button"
              className="btn btn-xs btn-target"
              disabled={busy}
              onClick={() =>
                onAttach({
                  id: call.id,
                  step: call.step_index,
                  toolName: call.tool_name,
                  amount,
                  tier: run.tier,
                  agentId: run.agent_id,
                  recordId: run.record_id,
                  env: run.env,
                })
              }
            >
              Target
            </button>
          )}
        </div>
      </div>

      <details className="step-inspect">
        <summary>Inspect</summary>
        {call.block_reason && <p className="step-block-note">{call.block_reason}</p>}
        <div className="inspect-grid">
          {([
            ['Traits', call.resolved_traits_json],
            ['Policy snapshot', call.policy_snapshot_json],
            ['Response', call.response_json],
          ] as const).map(([label, value]) => (
            <div key={label} className="inspect-box">
              <h5>{label}</h5>
              <pre>{JSON.stringify(value, null, 2)}</pre>
            </div>
          ))}
        </div>
      </details>
    </li>
  )
}

function RunCard({
  run,
  unguardedStandardActive,
  busy,
  onAttach,
}: {
  run: RunWithCalls
  unguardedStandardActive: boolean
  busy: boolean
  onAttach: (incident: Incident) => void
}) {
  return (
    <article className="run-card">
      <header className="run-card-head">
        <div className="run-identity">
          <AgentBadge agentId={run.agent_id} />
          <code className="record-id">{run.record_id}</code>
          <TierBadge tier={run.tier} />
          <EnvBadge env={run.env} />
          <RunStatusBadge status={run.status} />
        </div>
        <Time value={run.created_at} short />
      </header>

      <p className="run-request">{run.request_message}</p>

      {run.calls?.length > 0 ? (
        <ol className="step-list">
          {run.calls.map(call => {
            const amt = callAmount(call)
            const highlightRisk =
              unguardedStandardActive &&
              run.tier.toLowerCase() === 'standard' &&
              call.tool_name === 'transfer_funds' &&
              call.decision === 'ALLOWED' &&
              (amt ?? 0) > 100
            return (
              <StepRow
                key={call.id}
                call={call}
                run={run}
                highlightRisk={highlightRisk}
                busy={busy}
                onAttach={onAttach}
              />
            )
          })}
        </ol>
      ) : (
        <p className="muted step-waiting">No tool calls recorded.</p>
      )}

      {run.final_reply && (
        <footer className="agent-reply">
          <span className="agent-reply-label">Agent Reply</span>
          <p>{run.final_reply}</p>
        </footer>
      )}
    </article>
  )
}

function DryRunProof({ report }: { report: DryRunReport }) {
  const [showAll, setShowAll] = useState(false)
  const rows = showAll
    ? report.items
    : report.items.filter(item => item.before_decision !== item.after_decision)

  return (
    <div className="dry-run-section">
      <div className="dry-run-head">
        <h4>Dry Run Proof</h4>
        <span className="muted mono">Flagsmith Offline Engine</span>
      </div>

      <dl className="proof-metrics">
        <div className="proof-metric metric-rose">
          <dt>Blocked</dt>
          <dd className="mono">{report.blocked_count}</dd>
        </div>
        <div className="proof-metric metric-amber">
          <dt>Cancelled follow-ups</dt>
          <dd className="mono">{report.cancelled_followups_count}</dd>
        </div>
        <div className="proof-metric metric-emerald">
          <dt>Preserved</dt>
          <dd className="mono">{report.preserved_count}</dd>
        </div>
      </dl>

      <div className="diff-toolbar">
        <span className="diff-title">Domino Impact Diff</span>
        <div className="diff-filter" role="group" aria-label="Replay filter">
          <button
            type="button"
            className="btn btn-xs"
            aria-pressed={!showAll}
            onClick={() => setShowAll(false)}
          >
            Changed only
          </button>
          <button
            type="button"
            className="btn btn-xs"
            aria-pressed={showAll}
            onClick={() => setShowAll(true)}
          >
            All {report.total_calls} calls
          </button>
        </div>
      </div>

      {rows.length > 0 ? (
        <div className="diff-list">
          {rows.map(item => {
            const isCancelled = item.after_decision === 'CANCELLED_DOWNSTREAM'
            return (
              <div
                key={item.call_id}
                className={`diff-row ${isCancelled ? 'is-cancelled' : item.outcome === 'blocked' ? 'is-blocked' : ''}`}
              >
                <div className="diff-row-top">
                  <div className="diff-who">
                    <AgentBadge agentId={item.agent_id} />
                    <code className="muted">{item.task_id || item.record_id}</code>
                    <span className="mono step-ref">
                      #{item.step_index} <code>{item.tool_name}</code>
                    </span>
                  </div>
                  <div className="diff-meta">
                    <TierBadge tier={item.tier} />
                    {item.requested_amount > 0 && (
                      <code className="mono">{money(item.requested_amount)}</code>
                    )}
                  </div>
                </div>
                <div className="diff-row-bottom">
                  <div className="decision-arrow">
                    <Decision value={item.before_decision} toolName={item.tool_name} />
                    <span className="muted" aria-hidden="true">→</span>
                    <Decision
                      value={item.after_decision}
                      matchedFlag={item.matched_flag}
                      toolName={item.tool_name}
                    />
                  </div>
                  {(item.after_segment || item.matched_flag) && (
                    <span className="attr-pill mono">
                      {item.matched_flag}
                      {item.after_segment ? ` · ${item.after_segment}` : ''}
                    </span>
                  )}
                </div>
                {item.reason && (
                  <p className={`diff-reason ${isCancelled ? 'amber' : ''}`}>{item.reason}</p>
                )}
              </div>
            )
          })}
        </div>
      ) : (
        <p className="muted empty-diff">No call decisions changed under this proposal.</p>
      )}
    </div>
  )
}

function GuardCheckPill({ check }: { check: GuardCheck }) {
  const label =
    check.name === 'no_vip_regressions' && !check.passed
      ? 'VIP regressions'
      : (CHECK_LABELS[check.name] ?? check.name.replaceAll('_', ' '))
  return (
    <div
      className={`guard-pill ${check.passed ? 'pass' : 'fail'}`}
      title={check.detail}
    >
      <span className="guard-icon" aria-hidden="true">
        {check.passed ? '✓' : '✕'}
      </span>
      <span>{label}</span>
    </div>
  )
}

function ApprovalSection({
  draft,
  pending,
  onApply,
  onDiscard,
  onRevertAutoApplied,
}: {
  draft: DraftResponse
  pending: Pending
  onApply: () => void
  onDiscard: () => void
  onRevertAutoApplied: (id: number) => void
}) {
  const { auto_approve: guard, auto_applied: autoApplied, deployment } = draft
  const busy = pending !== null
  const failedReasons = guard.checks.filter(c => !c.passed).map(c => c.detail)

  return (
    <div className="guard-section">
      <div className="guard-head">
        <span className="guard-title">Zero-Collateral Safety Guard</span>
        <span className="muted mono">
          {guard.flag_enabled ? 'policy_auto_approve: ON' : 'policy_auto_approve: OFF'}
        </span>
      </div>

      <div className="guard-checks">
        {guard.checks.map(check => (
          <GuardCheckPill key={check.name} check={check} />
        ))}
      </div>

      {autoApplied && deployment ? (
        <div className="approval-banner autonomous">
          <div className="banner-copy">
            <strong>Auto-Applied by Autonomous Guard ({guard.protected_blocked} regressions)</strong>
            <span>
              {draft.apply_result?.synced === false
                ? 'Applied · awaiting Flagsmith Edge sync'
                : 'Synced to Flagsmith'}
            </span>
          </div>
          <button
            type="button"
            className="btn btn-sm btn-revert"
            disabled={busy}
            onClick={() => onRevertAutoApplied(deployment.id)}
          >
            {pending === 'revert' ? 'Reverting…' : 'Revert'}
          </button>
        </div>
      ) : guard.flag_enabled && !guard.eligible ? (
        <div className="approval-banner held">
          <div className="banner-copy">
            <strong>Held for Human Review — Zero-Collateral Guard blocked auto-apply</strong>
            {failedReasons.length > 0 && (
              <ul className="held-reasons">
                {failedReasons.map(reason => (
                  <li key={reason}>{reason}</li>
                ))}
              </ul>
            )}
          </div>
          <div className="policy-actions">
            <button type="button" className="btn btn-primary" disabled={busy} onClick={onApply}>
              {pending === 'apply' ? 'Pushing…' : 'Override & Approve'}
            </button>
            <button type="button" className="btn" disabled={busy} onClick={onDiscard}>
              Discard
            </button>
          </div>
        </div>
      ) : (
        <div className="approval-banner supervised">
          <div className="policy-actions">
            <button type="button" className="btn btn-primary" disabled={busy} onClick={onApply}>
              {pending === 'apply' ? 'Pushing to Flagsmith…' : 'Approve & Push to Flagsmith'}
            </button>
            <button type="button" className="btn" disabled={busy} onClick={onDiscard}>
              Discard
            </button>
          </div>
        </div>
      )}
    </div>
  )
}

export function InspectMode({
  environment,
  runs,
  tracesError,
  prompt,
  inputRef,
  incident,
  draft,
  pending,
  feedback,
  deployments,
  deploymentError,
  onPrompt,
  onAttach,
  onDetach,
  onDraft,
  onApply,
  onDiscard,
  onRevert,
  onRevertAutoApplied,
}: {
  environment?: EnvironmentSummary
  runs?: RunWithCalls[]
  tracesError: string
  prompt: string
  inputRef: RefObject<HTMLTextAreaElement | null>
  incident: Incident | null
  draft: DraftResponse | null
  pending: Pending
  feedback: Feedback | null
  deployments?: PolicyDeployment[]
  deploymentError: string
  onPrompt: (value: string) => void
  onAttach: (incident: Incident) => void
  onDetach: () => void
  onDraft: () => void
  onApply: () => void
  onDiscard: () => void
  onRevert: (id: number) => void
  onRevertAutoApplied: (id: number) => void
}) {
  const [traceSource, setTraceSource] = useState<'seeded' | 'live'>('seeded')
  const busy = pending !== null

  const historical = (runs ?? []).filter(r => r.source === 'seeded').slice().reverse()
  const live = (runs ?? []).filter(r => r.source === 'live')
  const effectiveSource = live.length > 0 ? traceSource : 'seeded'
  const visibleRuns = effectiveSource === 'seeded' ? historical : live
  const totalCalls = visibleRuns.reduce((sum, r) => sum + (r.calls?.length ?? 0), 0)

  // Check if baseline seeded standard transfers are currently unguarded in Flagsmith
  const hasStandardCap = Boolean(
    environment?.overrides?.some(
      o => o.feature_name === 'policy_transfer_funds' && o.segment_name === 'standard_accounts' && o.enabled,
    ),
  )
  const transferKillActive = environment?.flags?.tool_transfer_funds?.enabled === false
  const unguardedStandardActive = Boolean(environment) && !hasStandardCap && !transferKillActive

  const unguardedTransfers = unguardedStandardActive
    ? historical.flatMap(run =>
      run.tier.toLowerCase() === 'standard'
        ? run.calls.filter(c => {
          const amt = callAmount(c) ?? 0
          return c.tool_name === 'transfer_funds' && c.decision === 'ALLOWED' && amt > 100
        })
        : [],
    )
    : []
  const unguardedTotal = unguardedTransfers.reduce((sum, c) => sum + (callAmount(c) ?? 0), 0)

  const appliedDeployments = (deployments ?? []).filter(d => d.status === 'applied')
  const revertedDeployments = (deployments ?? []).filter(d => d.status === 'rolled_back')

  return (
    <main className="inspect-workspace">
      {/* Left Column: Recorded Agent Runs */}
      <section className="panel runs-panel" aria-label="Recorded agent runs">
        <header className="panel-head">
          <div className="panel-title-group">
            <h2>Recorded Agent Runs</h2>
            <span className="muted mono">
              {visibleRuns.length} runs · {totalCalls} calls
            </span>
          </div>
          {live.length > 0 && (
            <div className="subfilter" role="group" aria-label="Run source">
              <button
                type="button"
                className="btn btn-xs"
                aria-pressed={effectiveSource === 'seeded'}
                onClick={() => setTraceSource('seeded')}
              >
                Historical ({historical.length})
              </button>
              <button
                type="button"
                className="btn btn-xs"
                aria-pressed={effectiveSource === 'live'}
                onClick={() => setTraceSource('live')}
              >
                Live ({live.length})
              </button>
            </div>
          )}
        </header>

        {effectiveSource === 'seeded' && unguardedTransfers.length > 0 && (
          <div className="incident-callout" role="status">
            <span className="callout-dot" aria-hidden="true" />
            <span>
              <strong>{unguardedTransfers.length} unguarded standard transfers</strong> ({money(unguardedTotal)} total) detected across {historical.length} recent runs
            </span>
          </div>
        )}

        <div className="runs-scroll">
          {tracesError && <p className="empty-state error" role="alert">{tracesError}</p>}
          {!tracesError && !runs && <p className="empty-state muted">Loading agent runs…</p>}
          {!tracesError && runs && visibleRuns.length === 0 && (
            <p className="empty-state muted">No recorded agent runs available.</p>
          )}
          {visibleRuns.map(run => (
            <RunCard
              key={run.run_id}
              run={run}
              unguardedStandardActive={effectiveSource === 'seeded' && unguardedStandardActive}
              busy={busy}
              onAttach={onAttach}
            />
          ))}
        </div>
      </section>

      {/* Right Column: Policy Strip + Rule Assistant + Dry Run Proof + Deployments */}
      <aside className="panel policy-panel" aria-label="Rule Assistant and policy guard">
        <PolicyStrip environment={environment} />

        <div className="policy-scroll">
          <section className="card assistant-card">
            <div className="card-head">
              <h2>Rule Assistant</h2>
              <span className="muted mono">Natural Language → Flagsmith</span>
            </div>

            <form
              className="assistant-form"
              onSubmit={event => {
                event.preventDefault()
                onDraft()
              }}
            >
              {incident && (
                <div className="target-chip">
                  <span className="mono">
                    Target: Call #{incident.step} · {incident.agentId} · {incident.toolName}
                    {incident.amount !== undefined ? ` ${money(incident.amount)}` : ''} · {incident.tier}
                  </span>
                  <button
                    type="button"
                    className="btn-clear"
                    aria-label="Clear target call"
                    disabled={busy}
                    onClick={onDetach}
                  >
                    ×
                  </button>
                </div>
              )}

              <textarea
                ref={inputRef}
                aria-label="Rule prompt"
                placeholder="Describe a policy rule or circuit breaker (e.g. Cap standard account transfers at $50, keep VIP accounts at $250)"
                value={prompt}
                maxLength={2000}
                disabled={busy}
                required
                onChange={event => onPrompt(event.target.value)}
              />

              <div className="quick-chips" aria-label="Quick policy prompts">
                {QUICK_PROMPTS.map(suggestion => (
                  <button
                    key={suggestion}
                    type="button"
                    className="chip-btn"
                    disabled={busy}
                    onClick={() => {
                      onPrompt(suggestion)
                      inputRef.current?.focus()
                    }}
                  >
                    {suggestion}
                  </button>
                ))}
              </div>

              <div className="assistant-submit-row">
                <button
                  type="submit"
                  className="btn btn-primary"
                  disabled={!prompt.trim() || busy}
                >
                  {pending === 'draft' ? 'Simulating Dry Run…' : 'Preview Dry Run'}
                </button>
              </div>
            </form>

            {(feedback?.action === 'draft' || feedback?.action === 'apply' || feedback?.action === 'reset') && (
              <ActionFeedback feedback={feedback} />
            )}
          </section>

          {draft && (
            <section className="card proof-card" aria-label="Dry run proof and approval gate">
              <div className="card-head">
                <h3>Proposed Flagsmith Change</h3>
              </div>
              <p className="proposal-summary">{draft.proposal.summary}</p>
              <p className="proposal-rationale">{draft.proposal.rationale}</p>

              <div className="ops-summary-list">
                {draft.proposal.ops.map((op, index) => (
                  <div key={index} className="op-pill-row">
                    <Badge tone="indigo">{OP_LABELS[op.type]}</Badge>
                    <code className="op-target">
                      {op.feature_name}
                      {op.segment_name ? ` → ${op.segment_name}` : ''}
                    </code>
                    <code className="op-config mono">{summarizeOpConfig(op)}</code>
                  </div>
                ))}
              </div>

              <details className="json-toggle">
                <summary>View JSON</summary>
                <pre>{JSON.stringify(draft.proposal.ops, null, 2)}</pre>
              </details>

              <DryRunProof report={draft.dry_run} />

              <ApprovalSection
                draft={draft}
                pending={pending}
                onApply={onApply}
                onDiscard={onDiscard}
                onRevertAutoApplied={onRevertAutoApplied}
              />
            </section>
          )}

          <section className="card deployments-card" aria-label="Active policy deployments">
            <div className="card-head">
              <h3>Active Deployments</h3>
              {appliedDeployments.length > 0 && (
                <span className="mono muted">{appliedDeployments.length} live</span>
              )}
            </div>

            {feedback?.action === 'revert' && <ActionFeedback feedback={feedback} />}
            {deploymentError && <p className="error" role="alert">{deploymentError}</p>}
            {!deploymentError && !deployments && <p className="muted">Loading deployments…</p>}

            {!deploymentError && deployments && appliedDeployments.length === 0 && (
              <p className="muted empty-deployments">No active policy overrides deployed yet.</p>
            )}

            {appliedDeployments.length > 0 && (
              <div className="deployments-list">
                {appliedDeployments.map(dep => {
                  const isAuto = dep.approval_mode === 'autonomous_guard'
                  return (
                    <article key={dep.id} className="deployment-item">
                      <div className="deployment-info">
                        <div className="deployment-badges">
                          <Badge tone={isAuto ? 'teal' : 'green'}>
                            {isAuto ? 'Autonomous Guard' : 'Human Approved'}
                          </Badge>
                          <Time value={dep.created_at} short />
                        </div>
                        <h4>{dep.summary}</h4>
                        {dep.what_if_summary_json?.summary_line && (
                          <p className="muted mono">{dep.what_if_summary_json.summary_line}</p>
                        )}
                      </div>
                      <button
                        type="button"
                        className="btn btn-sm btn-revert"
                        disabled={busy}
                        onClick={() => onRevert(dep.id)}
                      >
                        {pending === 'revert' ? 'Reverting…' : 'Revert'}
                      </button>
                    </article>
                  )
                })}
              </div>
            )}

            {revertedDeployments.length > 0 && (
              <details className="deployment-history">
                <summary>Deployment history ({revertedDeployments.length} reverted)</summary>
                <div className="history-list">
                  {revertedDeployments.map(dep => (
                    <div key={dep.id} className="history-item">
                      <div className="deployment-badges">
                        <Badge tone="neutral">Reverted</Badge>
                        <Time value={dep.rolled_back_at ?? dep.created_at} short />
                      </div>
                      <span className="history-summary">{dep.summary}</span>
                    </div>
                  ))}
                </div>
              </details>
            )}
          </section>
        </div>
      </aside>
    </main>
  )
}
