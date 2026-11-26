import { Check, CircleDot, Pause, Play, Square, X } from 'lucide-react'
import { useEffect, useMemo, useRef, useState } from 'react'
import type {
  AgentRun,
  BatchStatus,
  EnvironmentSummary,
  RunWithCalls,
  ToolCall,
  ToolVisibilityChange,
} from './api'
import { CircuitFlow } from './CircuitFlow'
import {
  callAmount,
  callArgSummary,
  formatClock,
  formatTier,
  MetaLine,
  money,
  RunStatusChip,
  StatusChip,
  type StateTone,
} from './ui'

export type BatchAction = 'run-batch' | 'pause' | 'resume' | 'stop'

const DEMO_TASKS = [
  {
    index: 1,
    taskId: 'task-live-1',
    agent: 'finance-bot',
    record: 'REC-2001',
    tier: 'vip',
    env: 'prod',
    title: 'Transfer $180 enterprise SLA credit for REC-2001',
  },
  {
    index: 2,
    taskId: 'task-live-2',
    agent: 'finance-bot',
    record: 'REC-2002',
    tier: 'standard',
    env: 'prod',
    title: 'Disburse $400 vendor settlement for REC-2002',
  },
  {
    index: 3,
    taskId: 'task-live-3',
    agent: 'finance-bot',
    record: 'REC-2003',
    tier: 'vip',
    env: 'prod',
    title: 'Process $90 VIP partner payout for REC-2003',
  },
  {
    index: 4,
    taskId: 'task-live-4',
    agent: 'infra-bot',
    record: 'SVC-2004',
    tier: 'standard',
    env: 'prod',
    title: 'Purge production cache on SVC-2004 via modify_infra',
  },
] as const

const TOOL_ORDER = ['tool_read_data', 'tool_transfer_funds', 'tool_modify_infra', 'tool_send_message']

type LiveLogEntry = {
  id: string
  time: string
  tone: StateTone
  text: string
}

function summarizeRunOutcome(run: RunWithCalls): string {
  const blocked = run.calls.find(c => c.decision !== 'ALLOWED')
  if (blocked) {
    if (blocked.decision === 'BLOCKED_KILL_SWITCH') {
      return `Blocked by ${blocked.matched_flag ?? `tool_${blocked.tool_name}`} kill switch, escalated`
    }
    const snap = blocked.policy_snapshot_json as Record<string, unknown> | null
    if (snap && typeof snap.max_amount === 'number') {
      return `Blocked by ${money(snap.max_amount)} cap, escalated`
    }
    if (snap && Array.isArray(snap.blocked_envs) && snap.blocked_envs.length > 0) {
      return `Blocked in ${snap.blocked_envs.join(', ')} environment, escalated`
    }
    return blocked.block_reason || 'Blocked by Flagsmith policy, escalated'
  }
  const transfer = run.calls.find(c => c.tool_name === 'transfer_funds')
  if (transfer) {
    const amt = callAmount(transfer)
    return amt !== undefined ? `Allowed ${money(amt)} transfer and notified owner` : 'Transfer executed'
  }
  if (run.final_reply) return run.final_reply
  if (run.status === 'running') return 'Running MCP tool sequence…'
  return 'Completed'
}

export function LiveCircuitMode({
  environment,
  runs,
  tracesError,
  batch,
  batchError,
  busy,
  syncPulse,
  toolsPulse,
  latestCall,
  lastRun,
  lastVisibilityChange,
  onBatch,
}: {
  environment?: EnvironmentSummary
  runs?: RunWithCalls[]
  tracesError: string
  batch?: BatchStatus
  batchError: string
  busy: boolean
  syncPulse: boolean
  toolsPulse: boolean
  latestCall: ToolCall | null
  lastRun: AgentRun | null
  lastVisibilityChange: { changes: ToolVisibilityChange[]; pulse: boolean } | null
  onBatch: (action: BatchAction, pace?: number) => void
}) {
  const [removedTools, setRemovedTools] = useState<Record<string, string>>({})
  const [extraLog, setExtraLog] = useState<LiveLogEntry[]>([])
  const seenVisibilityRef = useRef<string>('')

  const liveRuns = useMemo(
    () =>
      (runs ?? [])
        .filter(run => run.source === 'live')
        .slice()
        .sort((a, b) => new Date(a.created_at).getTime() - new Date(b.created_at).getTime()),
    [runs],
  )

  // Map each of the 4 demo tasks to its latest live run (if any).
  const runByTask = useMemo(() => {
    const map = new Map<string, RunWithCalls>()
    for (const run of liveRuns) {
      map.set(run.task_id, run)
    }
    return map
  }, [liveRuns])

  // Record timestamp whenever Flagsmith removes a tool via tools/list_changed.
  useEffect(() => {
    if (!lastVisibilityChange?.changes?.length) return
    const key = lastVisibilityChange.changes.map(c => `${c.tool_name}:${c.enabled}`).join(',')
    if (key === seenVisibilityRef.current) return
    seenVisibilityRef.current = key
    const nowIso = new Date().toISOString()
    const nowClock = formatClock(nowIso, true)

    setRemovedTools(prev => {
      const next = { ...prev }
      for (const change of lastVisibilityChange.changes) {
        if (!change.enabled) {
          next[change.tool_name] = nowClock
        } else {
          delete next[change.tool_name]
        }
      }
      return next
    })

    const newEntries: LiveLogEntry[] = lastVisibilityChange.changes.map((change, idx) => ({
      id: `vis-${nowIso}-${idx}-${change.tool_name}`,
      time: nowIso,
      tone: change.enabled ? 'allow' : 'block',
      text: change.enabled
        ? `${change.tool_name} restored via tools/list_changed`
        : `${change.tool_name} removed by Flagsmith kill switch`,
    }))
    setExtraLog(prev => [...newEntries, ...prev].slice(0, 16))
  }, [lastVisibilityChange])

  // Clear local removal notices when demo resets (no live runs and tools re-enabled).
  useEffect(() => {
    const flags = environment?.flags ?? {}
    setRemovedTools(prev => {
      let changed = false
      const next = { ...prev }
      for (const tool of Object.keys(next)) {
        if (flags[`tool_${tool}`]?.enabled) {
          delete next[tool]
          changed = true
        }
      }
      return changed ? next : prev
    })
  }, [environment])

  const state = batch?.state ?? 'idle'
  const running = state === 'running'
  const paused = state === 'paused'
  const active = running || paused
  const total = batch?.total_tasks ?? 4
  const index = batch?.current_ticket_index ?? 0

  const statusText = paused
    ? `Task ${index} of ${total} · Paused — flip a switch in Flagsmith`
    : running
      ? `Task ${index} of ${total} · 2.5s pacing`
      : state === 'completed'
        ? `Completed · ${total} of ${total}`
        : state === 'stopped'
          ? `Stopped · ${index} of ${total}`
          : state === 'error'
            ? 'Batch error'
            : `Idle · ${total} tasks ready`

  // Build ordered tool rows for Agent's toolset.
  const flags = environment?.flags ?? {}
  const infraRollout = Boolean(
    environment?.overrides?.some(
      o => o.feature_name === 'tool_modify_infra' && o.segment_name === 'rollout_20_pct' && o.enabled,
    ),
  )
  const toolRows = useMemo(() => {
    const keys = Object.keys(flags)
      .filter(name => name.startsWith('tool_'))
      .sort((a, b) => {
        const ia = TOOL_ORDER.indexOf(a)
        const ib = TOOL_ORDER.indexOf(b)
        if (ia !== -1 && ib !== -1) return ia - ib
        if (ia !== -1) return -1
        if (ib !== -1) return 1
        return a.localeCompare(b)
      })

    const activeToolList = batch?.active_tools && batch.active_tools.length > 0 ? batch.active_tools : null

    return keys.map(flagName => {
      const toolName = flagName.replace(/^tool_/, '')
      const enabled = flags[flagName].enabled
      const isRolloutDefault = flagName === 'tool_modify_infra' && !enabled && infraRollout
      const inAgentList = activeToolList ? activeToolList.includes(toolName) : enabled
      const isKilled = !enabled && !isRolloutDefault
      return {
        flagName,
        toolName,
        enabled,
        isRolloutDefault,
        inAgentList,
        isKilled,
        removedAt: removedTools[toolName],
      }
    })
  }, [flags, infraRollout, batch?.active_tools, removedTools])

  // Build newest-first Event Log (max 8 entries) combining real tool calls + visibility changes + sync.
  const eventLog = useMemo(() => {
    const entries: LiveLogEntry[] = [...extraLog]
    for (const run of liveRuns) {
      for (const call of run.calls) {
        const blocked = call.decision !== 'ALLOWED'
        const summary = callArgSummary(call)
        entries.push({
          id: `call-${call.id}`,
          time: call.created_at,
          tone: blocked ? 'block' : 'allow',
          text: `${call.tool_name}${summary ? ` (${summary})` : ''} · ${blocked ? 'blocked' : 'allowed'}`,
        })
      }
    }
    if (environment?.updated_at) {
      entries.push({
        id: `sync-${environment.updated_at}`,
        time: environment.updated_at,
        tone: 'muted',
        text: 'Flagsmith Edge document synced',
      })
    }
    entries.sort((a, b) => new Date(b.time).getTime() - new Date(a.time).getTime())
    return entries.slice(0, 8)
  }, [extraLog, liveRuns, environment?.updated_at])

  return (
    <main className="live-layout">
      <CircuitFlow
        environment={environment}
        batch={batch}
        liveRuns={liveRuns}
        latestCall={latestCall}
        lastRun={lastRun}
        syncPulse={syncPulse}
        toolsPulse={toolsPulse}
        lastVisibilityChange={lastVisibilityChange}
      />

      <section className="live-controls" aria-label="Live batch controls">
        <div className="action-row">
          {!active ? (
            <button
              type="button"
              className="btn btn-primary"
              disabled={busy || !batch}
              onClick={() => onBatch('run-batch', 2500)}
            >
              <Play size={14} strokeWidth={1.75} aria-hidden="true" />
              <span>Run Live Batch</span>
            </button>
          ) : (
            <>
              <button
                type="button"
                className="btn btn-primary"
                disabled={busy}
                onClick={() => onBatch(paused ? 'resume' : 'pause')}
              >
                {paused ? (
                  <>
                    <Play size={14} strokeWidth={1.75} aria-hidden="true" />
                    <span>Resume</span>
                  </>
                ) : (
                  <>
                    <Pause size={14} strokeWidth={1.75} aria-hidden="true" />
                    <span>Pause</span>
                  </>
                )}
              </button>
              <button
                type="button"
                className="btn btn-secondary"
                disabled={busy}
                onClick={() => onBatch('stop')}
              >
                <Square size={13} strokeWidth={1.75} aria-hidden="true" />
                <span>Stop</span>
              </button>
            </>
          )}
        </div>

        <p className={`live-status-text ${paused ? 'tone-text-hold' : 'text-secondary'}`} role="status">
          {statusText}
        </p>
      </section>

      {(batchError || batch?.error) && (
        <p className="inline-feedback tone-block" role="alert">
          {batchError || batch?.error}
        </p>
      )}
      {tracesError && (
        <p className="inline-feedback tone-block" role="alert">
          {tracesError}
        </p>
      )}

      <div className="live-columns">
        {/* Left 60%: Batch stepper */}
        <section className="surface-panel live-batch-col" aria-label="Batch tasks">
          <header className="col-header">
            <div className="col-header-left">
              <h2>Batch</h2>
              <span className="text-meta mono">4 tasks · 2.5s pacing</span>
            </div>
          </header>

          <ol className="batch-stepper">
            {DEMO_TASKS.map(task => {
              const run = runByTask.get(task.taskId)
              const isCurrent = Boolean(run && batch?.current_run_id === run.run_id && active)
              const runStatus = run?.status ?? 'queued'
              const isDone = runStatus === 'completed' || runStatus === 'escalated' || runStatus === 'error'
              const hasBlocked = run?.calls.some(c => c.decision !== 'ALLOWED') ?? false

              return (
                <li
                  key={task.taskId}
                  className={`stepper-row ${isCurrent ? 'is-current' : ''} ${isDone ? 'is-done' : ''}`}
                >
                  <div
                    className={`step-marker ${
                      isCurrent
                        ? 'is-running'
                        : runStatus === 'completed'
                          ? 'is-allow'
                          : runStatus === 'escalated'
                            ? 'is-hold'
                            : runStatus === 'error'
                              ? 'is-block'
                              : ''
                    }`}
                    aria-hidden="true"
                  >
                    {runStatus === 'completed' ? (
                      <Check size={12} strokeWidth={2.2} />
                    ) : runStatus === 'error' ? (
                      <X size={12} strokeWidth={2.2} />
                    ) : (
                      <span className="mono">{task.index}</span>
                    )}
                  </div>

                  <div className="stepper-content">
                    <div className="stepper-top">
                      <p className="stepper-title">{task.title}</p>
                      {run ? (
                        <RunStatusChip status={run.status} />
                      ) : (
                        <span className="text-meta">Queued</span>
                      )}
                    </div>

                    <MetaLine
                      items={[
                        <span key="a" className="mono">{task.agent}</span>,
                        <span key="r" className="mono">{task.record}</span>,
                        formatTier(task.tier),
                        <span key="e" className="mono">{task.env}</span>,
                      ]}
                    />

                    {run && (
                      <p className={`stepper-outcome ${hasBlocked ? 'tone-text-hold' : 'text-secondary'}`}>
                        {summarizeRunOutcome(run)}
                      </p>
                    )}

                    {run && run.calls.length > 0 && (
                      <div className="stepper-calls">
                        {run.calls.map(call => {
                          const blocked = call.decision !== 'ALLOWED'
                          return (
                            <span key={call.id} className="stepper-call-token mono">
                              <span
                                className={`status-dot ${blocked ? 'dot-block' : 'dot-allow'}`}
                                aria-hidden="true"
                              />
                              <span>{call.tool_name}</span>
                            </span>
                          )
                        })}
                      </div>
                    )}
                  </div>

                  {isCurrent && <span className="stepper-progress" aria-hidden="true" />}
                </li>
              )
            })}
          </ol>
        </section>

        {/* Right 40%: Agent's toolset + Event log */}
        <aside className="surface-panel live-side-col" aria-label="Agent toolset and event log">
          <section className="side-section" aria-label="Agent toolset">
            <div className="section-head">
              <h2>Agent&apos;s toolset</h2>
              <span className="text-meta mono">
                {toolRows.filter(t => t.inAgentList).length} active
              </span>
            </div>

            {toolRows.length === 0 ? (
              <div className="skeleton-inline">
                <div className="skeleton-row" style={{ height: 24 }} />
                <div className="skeleton-row" style={{ height: 24 }} />
              </div>
            ) : (
              <ul className="toolset-list">
                {toolRows.map(row => (
                  <li
                    key={row.flagName}
                    className={`toolset-row ${row.isKilled ? 'is-killed' : ''}`}
                  >
                    <div className="toolset-row-main">
                      <code className="toolset-name">{row.toolName}</code>
                      {row.isRolloutDefault ? (
                        <span className="tool-switch-state tone-text-muted">
                          <CircleDot size={12} strokeWidth={1.75} aria-hidden="true" />
                          <span>20% rollout</span>
                        </span>
                      ) : row.isKilled ? (
                        <StatusChip tone="block" label="Removed" />
                      ) : (
                        <span className="tool-switch-state tone-text-allow">
                          <span className="status-dot dot-allow" aria-hidden="true" />
                          <span>Active</span>
                        </span>
                      )}
                    </div>
                    {row.isKilled && (
                      <p className="toolset-kill-note tone-text-block">
                        {row.toolName} removed by Flagsmith kill switch
                        {row.removedAt ? ` · ${row.removedAt}` : ''}
                      </p>
                    )}
                  </li>
                ))}
              </ul>
            )}
          </section>

          <section className="side-section event-log-section" aria-label="Event log">
            <div className="section-head">
              <h2>Event log</h2>
              <span className="text-meta mono">Latest {eventLog.length}</span>
            </div>

            {eventLog.length === 0 ? (
              <p className="empty-inline">
                Start the live batch to watch tool calls, escalations, and kill-switch events arrive.
              </p>
            ) : (
              <ul className="event-log-list">
                {eventLog.map(entry => (
                  <li key={entry.id} className="event-log-row">
                    <span className={`status-dot dot-${entry.tone}`} aria-hidden="true" />
                    <span className="event-log-text">{entry.text}</span>
                    <time className="event-log-time mono" dateTime={entry.time}>
                      {formatClock(entry.time, true)}
                    </time>
                  </li>
                ))}
              </ul>
            )}
          </section>
        </aside>
      </div>
    </main>
  )
}
