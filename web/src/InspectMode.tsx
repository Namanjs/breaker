import { ChevronRight } from 'lucide-react'
import { useEffect, useMemo, useState, type RefObject } from 'react'
import type {
  DraftResponse,
  EnvironmentSummary,
  PolicyDeployment,
  RunWithCalls,
  ToolCall,
} from './api'
import { ActionFeedback, InspectPolicyPanel } from './InspectPolicyPanel'
import {
  callAmount,
  callArgSummary,
  DecisionChip,
  formatTier,
  MetaLine,
  money,
  RunStatusChip,
  StatusChip,
  Time,
} from './ui'

export { ActionFeedback }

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

function isUnguardedRiskCall(run: RunWithCalls, call: ToolCall, unguardedStandardActive: boolean): boolean {
  if (!unguardedStandardActive) return false
  if (run.tier.toLowerCase() !== 'standard') return false
  const amt = callAmount(call) ?? 0
  return call.tool_name === 'transfer_funds' && call.decision === 'ALLOWED' && amt > 100
}

function makeIncident(run: RunWithCalls, call: ToolCall): Incident {
  return {
    id: call.id,
    step: call.step_index,
    toolName: call.tool_name,
    amount: callAmount(call),
    tier: run.tier,
    agentId: run.agent_id,
    recordId: run.record_id,
    env: run.env,
  }
}

function CallTimelineRow({
  call,
  run,
  isRisk,
  busy,
  onAttach,
}: {
  call: ToolCall
  run: RunWithCalls
  isRisk: boolean
  busy: boolean
  onAttach: (incident: Incident) => void
}) {
  const [inspectOpen, setInspectOpen] = useState(false)
  const isWriteTool = call.tool_name === 'transfer_funds' || call.tool_name === 'modify_infra'
  const argSummary = callArgSummary(call)

  return (
    <li className={`timeline-item ${isRisk ? 'is-risk' : ''} ${call.decision !== 'ALLOWED' ? 'is-blocked' : ''}`}>
      <span
        className={`timeline-node ${
          isRisk || call.decision !== 'ALLOWED' ? 'node-block' : 'node-allow'
        }`}
        aria-hidden="true"
      />
      <div className="timeline-row">
        <div className="timeline-left">
          <span className="mono timeline-step">#{call.step_index}</span>
          <code className="call-tool-name">{call.tool_name}</code>
          {argSummary && (
            <code className={`call-arg ${isRisk ? 'tone-text-block' : ''}`}>{argSummary}</code>
          )}
        </div>

        <div className="timeline-right">
          <DecisionChip
            value={call.decision}
            matchedFlag={call.matched_flag}
            toolName={call.tool_name}
            response={call.response_json}
            blockReason={call.block_reason}
            compact
          />
          {isWriteTool && (
            <button
              type="button"
              className="btn btn-secondary btn-xs"
              disabled={busy}
              onClick={() => onAttach(makeIncident(run, call))}
            >
              Target
            </button>
          )}
        </div>
      </div>

      {call.block_reason && (
        <p className="call-block-note">{call.block_reason}</p>
      )}

      <div className="timeline-inspect">
        <div className="timeline-inspect-bar">
          <button
            type="button"
            className="disclosure-btn"
            aria-expanded={inspectOpen}
            onClick={() => setInspectOpen(open => !open)}
          >
            <ChevronRight
              size={14}
              strokeWidth={1.5}
              className={`disclosure-chevron ${inspectOpen ? 'is-open' : ''}`}
            />
            <span>{inspectOpen ? 'Hide request & response' : 'Show request & response'}</span>
          </button>
          {call.matched_flag && (
            <code className="call-flag-name">
              {call.matched_flag}
              {call.matched_segment ? ` · ${call.matched_segment}` : ''}
            </code>
          )}
        </div>

        {inspectOpen && (
          <div className="inspect-payload">
            <pre className="code-block">
              {JSON.stringify(
                {
                  traits: call.resolved_traits_json,
                  policy: call.policy_snapshot_json,
                  response: call.response_json,
                },
                null,
                2,
              )}
            </pre>
          </div>
        )}
      </div>
    </li>
  )
}

function RunListItem({
  run,
  hasRisk,
  unguardedStandardActive,
  expanded,
  busy,
  onToggle,
  onAttach,
}: {
  run: RunWithCalls
  hasRisk: boolean
  unguardedStandardActive: boolean
  expanded: boolean
  busy: boolean
  onToggle: () => void
  onAttach: (incident: Incident) => void
}) {
  return (
    <li className={`run-item ${expanded ? 'is-expanded' : ''}`}>
      <button
        type="button"
        className="run-row-trigger"
        aria-expanded={expanded}
        onClick={onToggle}
      >
        <ChevronRight
          size={16}
          strokeWidth={1.5}
          className={`disclosure-chevron run-chevron ${expanded ? 'is-open' : ''}`}
          aria-hidden="true"
        />
        <div className="run-row-copy">
          <span className="run-row-title">{run.request_message}</span>
          <MetaLine
            items={[
              <span key="a" className="mono">{run.agent_id}</span>,
              <span key="r" className="mono">{run.record_id}</span>,
              formatTier(run.tier),
              <span key="e" className="mono">{run.env.toLowerCase()}</span>,
              hasRisk ? run.status : null,
              <Time key="t" value={run.created_at} short />,
            ]}
          />
        </div>
        <div className="run-row-status">
          {hasRisk ? (
            <StatusChip tone="block" label="Risk" />
          ) : (
            <RunStatusChip status={run.status} />
          )}
        </div>
      </button>

      {expanded && (
        <div className="run-timeline-wrap">
          {run.calls?.length > 0 ? (
            <ol className="run-timeline">
              {run.calls.map(call => (
                <CallTimelineRow
                  key={call.id}
                  call={call}
                  run={run}
                  isRisk={isUnguardedRiskCall(run, call, unguardedStandardActive)}
                  busy={busy}
                  onAttach={onAttach}
                />
              ))}
              {run.final_reply && (
                <li className="timeline-reply">
                  <span className="timeline-node node-muted" aria-hidden="true" />
                  <blockquote>{run.final_reply}</blockquote>
                </li>
              )}
            </ol>
          ) : (
            <p className="empty-inline">No tool calls recorded.</p>
          )}
        </div>
      )}
    </li>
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
  onDismissFeedback,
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
  onDismissFeedback?: () => void
}) {
  const [traceSource, setTraceSource] = useState<'seeded' | 'live'>('seeded')
  const [expandedRunId, setExpandedRunId] = useState<string | null>(null)
  const busy = pending !== null

  const hasStandardCap = Boolean(
    environment?.overrides?.some(
      o => o.feature_name === 'policy_transfer_funds' && o.segment_name === 'standard_accounts' && o.enabled,
    ),
  )
  const transferKillActive = environment?.flags?.tool_transfer_funds?.enabled === false
  const unguardedStandardActive = Boolean(environment) && !hasStandardCap && !transferKillActive

  const historical = useMemo(
    () => (runs ?? []).filter(r => r.source === 'seeded').slice().reverse(),
    [runs],
  )
  const live = useMemo(
    () => (runs ?? []).filter(r => r.source === 'live'),
    [runs],
  )
  const effectiveSource = live.length > 0 ? traceSource : 'seeded'
  const rawVisible = effectiveSource === 'seeded' ? historical : live
  const riskFlagActive = effectiveSource === 'seeded' && unguardedStandardActive

  const visibleRuns = useMemo(() => {
    const withRisk = rawVisible.map(run => ({
      run,
      hasRisk: run.calls.some(call => isUnguardedRiskCall(run, call, riskFlagActive)),
    }))
    // Risky runs sort first while keeping relative order within groups.
    withRisk.sort((a, b) => Number(b.hasRisk) - Number(a.hasRisk))
    return withRisk
  }, [rawVisible, riskFlagActive])

  const totalCalls = rawVisible.reduce((sum, r) => sum + (r.calls?.length ?? 0), 0)

  const unguardedEntries = useMemo(() => {
    if (!unguardedStandardActive) return []
    const items: Array<{ run: RunWithCalls; call: ToolCall }> = []
    for (const run of historical) {
      for (const call of run.calls) {
        if (isUnguardedRiskCall(run, call, true)) {
          items.push({ run, call })
        }
      }
    }
    return items
  }, [historical, unguardedStandardActive])

  const unguardedTotal = unguardedEntries.reduce((sum, item) => sum + (callAmount(item.call) ?? 0), 0)

  // Default to the first risky run (or first run) open when the list loads or switches source.
  const firstRunId = visibleRuns[0]?.run.run_id ?? null
  useEffect(() => {
    if (!firstRunId) return
    setExpandedRunId(current => {
      if (current && visibleRuns.some(item => item.run.run_id === current)) return current
      return firstRunId
    })
  }, [firstRunId, visibleRuns])

  function handleWriteRuleForRisk() {
    const first = unguardedEntries[0]
    if (!first) return
    setExpandedRunId(first.run.run_id)
    onAttach(makeIncident(first.run, first.call))
  }

  return (
    <main className="inspect-layout">
      <section className="surface-panel inspect-runs-col" aria-label="Agent runs">
        <header className="col-header">
          <div className="col-header-left">
            <h2>Agent runs</h2>
            <span className="text-meta mono">
              {visibleRuns.length} runs · {totalCalls} calls
            </span>
          </div>

          {live.length > 0 && (
            <div className="inline-toggle" role="group" aria-label="Run source">
              <button
                type="button"
                className={`inline-toggle-btn ${effectiveSource === 'seeded' ? 'is-active' : ''}`}
                aria-pressed={effectiveSource === 'seeded'}
                onClick={() => setTraceSource('seeded')}
              >
                Recorded ({historical.length})
              </button>
              <button
                type="button"
                className={`inline-toggle-btn ${effectiveSource === 'live' ? 'is-active' : ''}`}
                aria-pressed={effectiveSource === 'live'}
                onClick={() => setTraceSource('live')}
              >
                Live ({live.length})
              </button>
            </div>
          )}
        </header>

        <div className="col-scroll">
          {effectiveSource === 'seeded' && unguardedEntries.length > 0 && (
            <div className="risk-callout" role="status">
              <div className="risk-callout-line">
                <span className="status-dot dot-block" aria-hidden="true" />
                <p>
                  <strong>
                    {unguardedEntries.length} standard transfer{unguardedEntries.length === 1 ? '' : 's'} went through unguarded
                  </strong>
                  <span className="meta-sep" aria-hidden="true">·</span>
                  <span className="mono">{money(unguardedTotal)} total</span>
                </p>
              </div>
              <button
                type="button"
                className="btn btn-secondary btn-sm"
                disabled={busy}
                onClick={handleWriteRuleForRisk}
              >
                Write a rule for this
              </button>
            </div>
          )}

          {tracesError && (
            <p className="panel-state tone-text-block" role="alert">{tracesError}</p>
          )}

          {!tracesError && !runs && (
            <div className="skeleton-list" aria-label="Loading agent runs">
              <div className="skeleton-row" />
              <div className="skeleton-row" />
              <div className="skeleton-row" />
              <div className="skeleton-row" />
            </div>
          )}

          {!tracesError && runs && visibleRuns.length === 0 && (
            <p className="panel-state text-secondary">
              No recorded agent runs yet. Run a live batch or seed the demo to inspect calls.
            </p>
          )}

          {visibleRuns.length > 0 && (
            <ul className="runs-list">
              {visibleRuns.map(({ run, hasRisk }) => (
                <RunListItem
                  key={run.run_id}
                  run={run}
                  hasRisk={hasRisk}
                  unguardedStandardActive={riskFlagActive}
                  expanded={expandedRunId === run.run_id}
                  busy={busy}
                  onToggle={() =>
                    setExpandedRunId(current => (current === run.run_id ? null : run.run_id))
                  }
                  onAttach={onAttach}
                />
              ))}
            </ul>
          )}
        </div>
      </section>

      <InspectPolicyPanel
        environment={environment}
        prompt={prompt}
        inputRef={inputRef}
        incident={incident}
        draft={draft}
        pending={pending}
        feedback={feedback}
        deployments={deployments}
        deploymentError={deploymentError}
        onPrompt={onPrompt}
        onDetach={onDetach}
        onDraft={onDraft}
        onApply={onApply}
        onDiscard={onDiscard}
        onRevert={onRevert}
        onRevertAutoApplied={onRevertAutoApplied}
        onDismissFeedback={onDismissFeedback}
      />
    </main>
  )
}
