import { ArrowRight, Check, ChevronRight, CircleDot, X } from 'lucide-react'
import { useState, type RefObject } from 'react'
import type {
  DraftResponse,
  DryRunReport,
  EnvironmentSummary,
  GuardCheck,
  PolicyDeployment,
  PolicyOp,
} from './api'
import type { Feedback, Incident, Pending } from './InspectMode'
import {
  DecisionChip,
  MetaLine,
  money,
  parseFlagConfig,
  StatusChip,
  Time,
} from './ui'

export const QUICK_PROMPTS = [
  'Cap standard account transfers at $50, keep VIP accounts at $250',
  'Disable transfer_funds globally as an emergency kill switch',
  'Limit agents to 3 actions per run',
] as const

const TOOL_ORDER = ['tool_read_data', 'tool_transfer_funds', 'tool_modify_infra', 'tool_send_message']

const CHECK_LABELS: Record<string, string> = {
  no_self_escalation: 'No self-escalation',
  no_safe_tool_blocks: 'No safe-tool blocks',
  no_vip_regressions: '0 VIP regressions',
  addresses_target_risk: 'Addresses target risk',
}

function summarizeOp(op: PolicyOp): string {
  const target = op.segment_name ? `${op.feature_name} (${op.segment_name})` : op.feature_name
  if (op.type === 'remove_segment_override') return `Remove override on ${target}`
  if (op.remote_config && typeof op.remote_config === 'object') {
    const cfg = op.remote_config as Record<string, unknown>
    const parts: string[] = []
    if (typeof cfg.max_amount === 'number') parts.push(`max ${money(cfg.max_amount)}`)
    if (Array.isArray(cfg.blocked_envs) && cfg.blocked_envs.length > 0) {
      parts.push(`block ${cfg.blocked_envs.join(', ')}`)
    }
    if (typeof cfg.max_actions_per_run === 'number') {
      parts.push(`max ${cfg.max_actions_per_run} actions/run`)
    }
    if (parts.length > 0) return `${target} → ${parts.join(', ')}`
  }
  return `${target} → ${op.enabled ? 'On' : 'Off'}`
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

function CurrentPolicySection({ environment }: { environment?: EnvironmentSummary }) {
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

  const transferDefault = parseFlagConfig<{ max_amount?: number }>(flags.policy_transfer_funds)
  const transferVip = parseFlagConfig<{ max_amount?: number }>(
    overrides.find(o => o.feature_name === 'policy_transfer_funds' && o.segment_name === 'vip_accounts' && o.enabled),
  )
  const transferStd = parseFlagConfig<{ max_amount?: number }>(
    overrides.find(o => o.feature_name === 'policy_transfer_funds' && o.segment_name === 'standard_accounts' && o.enabled),
  )
  const infraDefault = parseFlagConfig<{ blocked_envs?: string[] }>(flags.policy_modify_infra)
  const guardrails = parseFlagConfig<{ max_actions_per_run?: number }>(flags.agent_guardrails)

  const standardLimit = transferStd?.max_amount ?? transferDefault?.max_amount
  const vipLimit = transferVip?.max_amount ?? transferDefault?.max_amount

  return (
    <section className="policy-section" aria-label="Current policy">
      <div className="section-head">
        <h2>Current policy</h2>
      </div>

      {!environment ? (
        <div className="skeleton-inline">
          <div className="skeleton-row" style={{ height: 18, width: '75%' }} />
          <div className="skeleton-row" style={{ height: 18, width: '60%' }} />
        </div>
      ) : (
        <>
          <dl className="policy-dl">
            <div className="policy-dl-row">
              <dt>Transfers</dt>
              <dd>
                {flags.policy_transfer_funds?.enabled ? (
                  <>
                    Up to <strong>{standardLimit !== undefined ? money(standardLimit) : 'unlimited'}</strong> standard
                    {vipLimit !== undefined && (
                      <>
                        , <strong>{money(vipLimit)}</strong> VIP
                      </>
                    )}
                  </>
                ) : (
                  <strong>Policy off</strong>
                )}
              </dd>
            </div>
            <div className="policy-dl-row">
              <dt>Infrastructure</dt>
              <dd>
                {flags.policy_modify_infra?.enabled && infraDefault?.blocked_envs?.length ? (
                  <>
                    {infraDefault.blocked_envs.includes('prod') ? 'Production' : infraDefault.blocked_envs.join(', ')}{' '}
                    changes <strong>blocked</strong>
                  </>
                ) : (
                  <strong>Unrestricted</strong>
                )}
              </dd>
            </div>
            {flags.agent_guardrails?.enabled && guardrails?.max_actions_per_run !== undefined && (
              <div className="policy-dl-row">
                <dt>Guardrail</dt>
                <dd>
                  Max <strong>{guardrails.max_actions_per_run}</strong> actions per run
                </dd>
              </div>
            )}
          </dl>

          <div className="tool-switch-strip" aria-label="Tool switches">
            {toolNames.map(flagName => {
              const flag = flags[flagName]
              const shortName = flagName.replace(/^tool_/, '')
              const isRolloutDefault = flagName === 'tool_modify_infra' && !flag.enabled && Boolean(rollout)
              const isTripped = !flag.enabled && !isRolloutDefault

              return (
                <div key={flagName} className="tool-switch-item">
                  <code className="tool-switch-name">{shortName}</code>
                  {isRolloutDefault ? (
                    <span className="tool-switch-state tone-text-muted">
                      <CircleDot size={12} strokeWidth={1.75} aria-hidden="true" />
                      <span>20% rollout</span>
                    </span>
                  ) : isTripped ? (
                    <span className="tool-switch-state tone-text-block">
                      <span className="status-dot dot-block" aria-hidden="true" />
                      <span>Tripped</span>
                    </span>
                  ) : (
                    <span className="tool-switch-state tone-text-allow">
                      <span className="status-dot dot-allow" aria-hidden="true" />
                      <span>On</span>
                    </span>
                  )}
                </div>
              )
            })}
          </div>
        </>
      )}
    </section>
  )
}

function GuardChecklistItem({ check }: { check: GuardCheck }) {
  const label =
    check.name === 'no_vip_regressions' && !check.passed
      ? 'VIP regressions detected'
      : (CHECK_LABELS[check.name] ?? check.name.replaceAll('_', ' '))
  return (
    <li className="guard-check-row">
      <span className={`guard-check-icon ${check.passed ? 'tone-text-allow' : 'tone-text-block'}`} aria-hidden="true">
        {check.passed ? <Check size={15} strokeWidth={2} /> : <X size={15} strokeWidth={2} />}
      </span>
      <div className="guard-check-text">
        <span className="guard-check-name">{label}</span>
        <span className="guard-check-detail">{check.detail}</span>
      </div>
    </li>
  )
}

function DryRunProofSection({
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
  const [changedOnly, setChangedOnly] = useState(true)
  const [showJson, setShowJson] = useState(false)

  const { dry_run: report, auto_approve: guard, auto_applied: autoApplied, deployment } = draft
  const busy = pending !== null
  const rows = changedOnly
    ? report.items.filter(item => item.before_decision !== item.after_decision)
    : report.items

  return (
    <section className="policy-section proof-section" aria-label="Dry run proof">
      <div className="section-head">
        <h2>Dry run proof</h2>
        <span className="text-meta mono">
          {guard.flag_enabled ? 'policy_auto_approve: on' : 'policy_auto_approve: off'}
        </span>
      </div>

      <p className="proof-headline">
        <span className="tone-text-block">{report.blocked_count} blocked</span>
        <span className="proof-sep" aria-hidden="true">·</span>
        <span className="text-secondary">
          {report.cancelled_followups_count} follow-up{report.cancelled_followups_count === 1 ? '' : 's'} cancelled
        </span>
        <span className="proof-sep" aria-hidden="true">·</span>
        <span className="tone-text-allow">{report.preserved_count} unchanged</span>
      </p>

      <p className="proof-summary">{draft.proposal.summary}</p>

      <div className="proof-ops">
        {draft.proposal.ops.map((op, index) => (
          <code key={index} className="proof-op-line">{summarizeOp(op)}</code>
        ))}
        <button
          type="button"
          className="disclosure-btn"
          aria-expanded={showJson}
          onClick={() => setShowJson(open => !open)}
        >
          <ChevronRight size={14} strokeWidth={1.5} className={`disclosure-chevron ${showJson ? 'is-open' : ''}`} />
          <span>{showJson ? 'Hide operations JSON' : 'Show operations JSON'}</span>
        </button>
        {showJson && (
          <pre className="code-block">{JSON.stringify(draft.proposal.ops, null, 2)}</pre>
        )}
      </div>

      <ul className="guard-checklist" aria-label="Zero-collateral safety guard checks">
        {guard.checks.map(check => (
          <GuardChecklistItem key={check.name} check={check} />
        ))}
      </ul>

      <div className="proof-diff-bar">
        <span className="text-meta">Replay impact</span>
        <div className="inline-toggle" role="group" aria-label="Replay filter">
          <button
            type="button"
            className={`inline-toggle-btn ${changedOnly ? 'is-active' : ''}`}
            aria-pressed={changedOnly}
            onClick={() => setChangedOnly(true)}
          >
            Changed only
          </button>
          <button
            type="button"
            className={`inline-toggle-btn ${!changedOnly ? 'is-active' : ''}`}
            aria-pressed={!changedOnly}
            onClick={() => setChangedOnly(false)}
          >
            All {report.total_calls} calls
          </button>
        </div>
      </div>

      {rows.length > 0 ? (
        <ul className="proof-diff-list">
          {rows.map(item => {
            const isCancelled = item.after_decision === 'CANCELLED_DOWNSTREAM'
            return (
              <li key={item.call_id} className="proof-diff-row">
                <div className="proof-diff-main">
                  <div className="proof-diff-left">
                    <span className="mono text-muted">#{item.step_index}</span>
                    <code className="call-tool-name">{item.tool_name}</code>
                    <MetaLine
                      items={[
                        <span key="rec" className="mono">{item.record_id || item.task_id}</span>,
                        item.requested_amount > 0 ? <span key="amt" className="mono">{money(item.requested_amount)}</span> : null,
                        item.tier.toLowerCase() === 'vip' ? 'VIP' : 'Standard',
                      ]}
                    />
                  </div>
                  <div className="proof-diff-right">
                    <span className="diff-transition">
                      <span className="text-meta">{item.before_decision === 'ALLOWED' ? 'Allowed' : 'Blocked'}</span>
                      <ArrowRight size={13} strokeWidth={1.5} className="text-muted" aria-hidden="true" />
                      <DecisionChip
                        value={item.after_decision}
                        matchedFlag={item.matched_flag}
                        toolName={item.tool_name}
                        compact={isCancelled}
                      />
                    </span>
                  </div>
                </div>
                {item.reason && (
                  <p className="proof-diff-reason">{item.reason}</p>
                )}
              </li>
            )
          })}
        </ul>
      ) : (
        <p className="empty-inline">No call decisions changed under this proposal.</p>
      )}

      <div className="proof-actions">
        {autoApplied && deployment ? (
          <div className="auto-applied-row" role="status">
            <span className="inline-feedback-body tone-text-allow">
              <Check size={16} strokeWidth={2} aria-hidden="true" />
              <span>
                Auto-applied · all {guard.checks.length} checks passed
                {draft.apply_result?.synced === false ? ' · awaiting Edge sync' : ' · synced'}
              </span>
            </span>
            <button
              type="button"
              className="btn btn-secondary btn-sm"
              disabled={busy}
              onClick={() => onRevertAutoApplied(deployment.id)}
            >
              {pending === 'revert' ? 'Reverting…' : 'Revert'}
            </button>
          </div>
        ) : guard.flag_enabled && !guard.eligible ? (
          <div className="held-approval">
            <p className="tone-text-hold held-heading">
              Held for human review — safety guard prevented auto-apply.
            </p>
            <div className="action-row">
              <button type="button" className="btn btn-primary" disabled={busy} onClick={onApply}>
                {pending === 'apply' ? 'Pushing…' : 'Override & Approve'}
              </button>
              <button type="button" className="btn btn-secondary" disabled={busy} onClick={onDiscard}>
                Discard
              </button>
            </div>
          </div>
        ) : (
          <div className="action-row">
            <button type="button" className="btn btn-primary" disabled={busy} onClick={onApply}>
              {pending === 'apply' ? 'Pushing to Flagsmith…' : 'Approve & Push to Flagsmith'}
            </button>
            <button type="button" className="btn btn-secondary" disabled={busy} onClick={onDiscard}>
              Discard
            </button>
          </div>
        )}
      </div>
    </section>
  )
}

export function InspectPolicyPanel({
  environment,
  prompt,
  inputRef,
  incident,
  draft,
  pending,
  feedback,
  deployments,
  deploymentError,
  onPrompt,
  onDetach,
  onDraft,
  onApply,
  onDiscard,
  onRevert,
  onRevertAutoApplied,
  onDismissFeedback,
}: {
  environment?: EnvironmentSummary
  prompt: string
  inputRef: RefObject<HTMLTextAreaElement | null>
  incident: Incident | null
  draft: DraftResponse | null
  pending: Pending
  feedback: Feedback | null
  deployments?: PolicyDeployment[]
  deploymentError: string
  onPrompt: (value: string) => void
  onDetach: () => void
  onDraft: () => void
  onApply: () => void
  onDiscard: () => void
  onRevert: (id: number) => void
  onRevertAutoApplied: (id: number) => void
  onDismissFeedback?: () => void
}) {
  const [historyOpen, setHistoryOpen] = useState(false)
  const busy = pending !== null
  const appliedDeployments = (deployments ?? []).filter(d => d.status === 'applied')
  const revertedDeployments = (deployments ?? []).filter(d => d.status === 'rolled_back')

  // Strictly one primary button per view: when Approve & Push is shown, Preview Dry Run steps down to secondary.
  const draftHasPrimaryAction = Boolean(draft && !draft.auto_applied)

  return (
    <aside className="surface-panel inspect-policy-col" aria-label="Policy workspace">
      <div className="col-scroll">
        <CurrentPolicySection environment={environment} />

        <section className="policy-section" aria-label="Write a rule">
          <div className="section-head">
            <h2>Write a rule</h2>
          </div>

          <form
            className="rule-form"
            onSubmit={event => {
              event.preventDefault()
              onDraft()
            }}
          >
            {incident && (
              <div className="target-attachment">
                <span className="mono">
                  Targeting #{incident.step} {incident.toolName} · {incident.recordId}
                  {incident.amount !== undefined ? ` · ${money(incident.amount)}` : ''}
                </span>
                <button
                  type="button"
                  className="btn-clear-icon"
                  aria-label="Clear target call"
                  disabled={busy}
                  onClick={onDetach}
                >
                  <X size={14} strokeWidth={1.5} aria-hidden="true" />
                </button>
              </div>
            )}

            <textarea
              ref={inputRef}
              className="rule-textarea"
              rows={3}
              aria-label="Rule prompt"
              placeholder="Describe a rule in plain English…"
              value={prompt}
              maxLength={2000}
              disabled={busy}
              required
              onChange={event => onPrompt(event.target.value)}
              onKeyDown={event => {
                if ((event.metaKey || event.ctrlKey) && event.key === 'Enter' && prompt.trim() && !busy) {
                  event.preventDefault()
                  onDraft()
                }
              }}
            />

            <div className="prompt-suggestions" aria-label="Example rules">
              {QUICK_PROMPTS.map(suggestion => (
                <button
                  key={suggestion}
                  type="button"
                  className="suggestion-chip"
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

            <div className="action-row">
              <button
                type="submit"
                className={`btn ${draftHasPrimaryAction ? 'btn-secondary' : 'btn-primary'}`}
                disabled={!prompt.trim() || busy}
              >
                {pending === 'draft' ? 'Simulating Dry Run…' : 'Preview Dry Run'}
              </button>
              <span className="kbd-hint" aria-hidden="true">
                <kbd>⌘</kbd><kbd>↵</kbd>
              </span>
            </div>
          </form>

          {(feedback?.action === 'draft' || feedback?.action === 'apply' || feedback?.action === 'reset') && (
            <ActionFeedback feedback={feedback} onDismiss={onDismissFeedback} />
          )}
        </section>

        {draft && (
          <DryRunProofSection
            draft={draft}
            pending={pending}
            onApply={onApply}
            onDiscard={onDiscard}
            onRevertAutoApplied={onRevertAutoApplied}
          />
        )}

        <section className="policy-section" aria-label="Active deployments">
          <div className="section-head">
            <h2>Active deployments</h2>
            {appliedDeployments.length > 0 && (
              <span className="text-meta mono">{appliedDeployments.length} live</span>
            )}
          </div>

          {feedback?.action === 'revert' && (
            <ActionFeedback feedback={feedback} onDismiss={onDismissFeedback} />
          )}

          {deploymentError && (
            <p className="inline-feedback tone-block" role="alert">{deploymentError}</p>
          )}

          {!deploymentError && !deployments && (
            <div className="skeleton-inline">
              <div className="skeleton-row" style={{ height: 32 }} />
            </div>
          )}

          {!deploymentError && deployments && appliedDeployments.length === 0 && (
            <p className="empty-inline">
              Rules you push to Flagsmith show up here, with one-click revert.
            </p>
          )}

          {appliedDeployments.length > 0 && (
            <ul className="deployments-list">
              {appliedDeployments.map(dep => {
                const isAuto = dep.approval_mode === 'autonomous_guard'
                return (
                  <li key={dep.id} className="deployment-row">
                    <div className="deployment-copy">
                      <p className="deployment-summary">{dep.summary}</p>
                      <MetaLine
                        items={[
                          <Time key="t" value={dep.created_at} short />,
                          dep.what_if_summary_json?.summary_line,
                        ]}
                      />
                    </div>
                    <div className="deployment-actions">
                      <StatusChip
                        tone="allow"
                        label={isAuto ? 'Auto-applied' : 'Applied'}
                      />
                      <button
                        type="button"
                        className="btn btn-secondary btn-sm"
                        disabled={busy}
                        onClick={() => onRevert(dep.id)}
                      >
                        {pending === 'revert' ? 'Reverting…' : 'Revert'}
                      </button>
                    </div>
                  </li>
                )
              })}
            </ul>
          )}

          {revertedDeployments.length > 0 && (
            <div className="reverted-block">
              <button
                type="button"
                className="disclosure-btn"
                aria-expanded={historyOpen}
                onClick={() => setHistoryOpen(open => !open)}
              >
                <ChevronRight
                  size={14}
                  strokeWidth={1.5}
                  className={`disclosure-chevron ${historyOpen ? 'is-open' : ''}`}
                />
                <span>Deployment history ({revertedDeployments.length} reverted)</span>
              </button>

              {historyOpen && (
                <ul className="reverted-list">
                  {revertedDeployments.map(dep => (
                    <li key={dep.id} className="reverted-row">
                      <span className="reverted-summary">{dep.summary}</span>
                      <MetaLine
                        items={[
                          'Reverted',
                          <Time key="t" value={dep.rolled_back_at ?? dep.created_at} short />,
                        ]}
                      />
                    </li>
                  ))}
                </ul>
              )}
            </div>
          )}
        </section>
      </div>
    </aside>
  )
}
