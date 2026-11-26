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
  AgentBadge,
  Badge,
  callArgSummary,
  Decision,
  EnvBadge,
  RunStatusBadge,
  TierBadge,
  Time,
} from './ui'

export type BatchAction = 'run-batch' | 'pause' | 'resume' | 'stop'

const PREVIEW_TASKS = [
  {
    id: 'Task 1',
    agent: 'finance-bot',
    record: 'REC-2001',
    tier: 'vip',
    env: 'prod',
    summary: 'VIP $180 SLA credit transfer',
  },
  {
    id: 'Task 2',
    agent: 'finance-bot',
    record: 'REC-2002',
    tier: 'standard',
    env: 'prod',
    summary: 'Standard $400 vendor disbursement',
  },
  {
    id: 'Task 3',
    agent: 'finance-bot',
    record: 'REC-2003',
    tier: 'vip',
    env: 'prod',
    summary: 'VIP $90 partner payout',
  },
  {
    id: 'Task 4',
    agent: 'infra-bot',
    record: 'SVC-2004',
    tier: 'standard',
    env: 'prod',
    summary: 'prod cache purge via modify_infra',
  },
] as const

function taskOrder(run: RunWithCalls): number {
  const match = run.task_id.match(/(\d+)$/)
  return match ? Number(match[1]) : 999
}

function LiveRunCard({ run, isCurrent }: { run: RunWithCalls; isCurrent: boolean }) {
  return (
    <article className={`run-card live-run-card ${isCurrent ? 'is-current' : ''}`}>
      <header className="run-card-head">
        <div className="run-identity">
          <AgentBadge agentId={run.agent_id} />
          <code className="record-id">{run.record_id}</code>
          <TierBadge tier={run.tier} />
          <EnvBadge env={run.env} />
          <RunStatusBadge status={run.status} />
          {isCurrent && <Badge tone="sky">IN FLIGHT</Badge>}
        </div>
        <div className="run-meta">
          <code className="muted">{run.task_id}</code>
          <Time value={run.created_at} short />
        </div>
      </header>

      <p className="run-request">{run.request_message}</p>

      {run.calls?.length > 0 ? (
        <ol className="step-list">
          {run.calls.map(call => {
            const argSummary = callArgSummary(call)
            const isBlocked = call.decision !== 'ALLOWED'
            return (
              <li key={call.id} className={`step-row ${isBlocked ? 'is-blocked' : ''}`}>
                <div className="step-main">
                  <span className="step-num mono">#{call.step_index}</span>
                  <code className="step-tool">{call.tool_name}</code>
                  {argSummary && <code className="step-arg">{argSummary}</code>}
                  <div className="step-right">
                    {(call.matched_flag || call.matched_segment) && (
                      <span className="attr-pill mono">
                        {call.matched_flag}
                        {call.matched_segment ? ` · ${call.matched_segment}` : ''}
                      </span>
                    )}
                    <Decision
                      value={call.decision}
                      matchedFlag={call.matched_flag}
                      toolName={call.tool_name}
                      response={call.response_json}
                      blockReason={call.block_reason}
                    />
                  </div>
                </div>
                {call.block_reason && <p className="step-block-note">{call.block_reason}</p>}
              </li>
            )
          })}
        </ol>
      ) : (
        <p className="muted step-waiting">
          {run.status === 'running' ? 'Waiting for first MCP tool call…' : 'No tool calls recorded.'}
        </p>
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
  const liveRuns = (runs ?? [])
    .filter(run => run.source === 'live')
    .slice()
    .sort((a, b) => {
      const timeDiff = new Date(a.created_at).getTime() - new Date(b.created_at).getTime()
      return timeDiff !== 0 ? timeDiff : taskOrder(a) - taskOrder(b)
    })

  const state = batch?.state ?? 'idle'
  const running = state === 'running'
  const paused = state === 'paused'
  const active = running || paused
  const total = batch?.total_tasks ?? 4
  const index = batch?.current_ticket_index ?? 0

  const progressText =
    paused ? `Task ${index} / ${total} · Paused — flip a Flagsmith switch now!`
      : running ? `Task ${index} / ${total} · Running`
        : state === 'completed' ? `Completed · ${total} / ${total}`
          : state === 'stopped' ? `Stopped (${index} / ${total})`
            : state === 'error' ? 'Batch Error'
              : `Idle · ${total} tasks ready`

  const progressTone =
    paused ? 'amber'
      : running ? 'sky'
        : state === 'completed' ? 'green'
          : state === 'error' ? 'red'
            : 'neutral'

  return (
    <main className="live-workspace">
      <div className="live-container">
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

        <section className="batch-bar" aria-label="Live batch controls">
          <div className="batch-buttons">
            <button
              type="button"
              className="btn btn-primary"
              disabled={busy || active || !batch}
              onClick={() => onBatch('run-batch', 2500)}
            >
              Run Live Batch
            </button>
            <button
              type="button"
              className="btn"
              disabled={busy || !active}
              onClick={() => onBatch(paused ? 'resume' : 'pause')}
            >
              {paused ? 'Resume' : 'Pause'}
            </button>
            <button
              type="button"
              className="btn"
              disabled={busy || !active}
              onClick={() => onBatch('stop')}
            >
              Stop
            </button>
          </div>
          <Badge tone={progressTone} className="batch-progress-badge">
            {progressText}
          </Badge>
        </section>

        {(batchError || batch?.error) && (
          <p className="inline-alert error" role="alert">
            {batchError || batch?.error}
          </p>
        )}
        {tracesError && (
          <p className="inline-alert error" role="alert">
            {tracesError}
          </p>
        )}

        <section className="live-stream" aria-label="Live multi-agent task stream">
          {liveRuns.length > 0 ? (
            <div className="runs-list">
              {liveRuns.map(run => (
                <LiveRunCard
                  key={run.run_id}
                  run={run}
                  isCurrent={batch?.current_run_id === run.run_id && active}
                />
              ))}
            </div>
          ) : (
            <div className="upcoming-preview">
              <div className="upcoming-header">
                <h3>Queued Multi-Agent Demo Batch</h3>
                <span className="muted mono">4 tasks · 2.5s pacing</span>
              </div>
              <div className="upcoming-rows">
                {PREVIEW_TASKS.map(task => (
                  <div key={task.id} className="upcoming-row">
                    <span className="mono muted">{task.id}</span>
                    <AgentBadge agentId={task.agent} />
                    <code className="record-id">{task.record}</code>
                    <TierBadge tier={task.tier} />
                    <EnvBadge env={task.env} />
                    <span className="upcoming-summary">{task.summary}</span>
                  </div>
                ))}
              </div>
            </div>
          )}
        </section>
      </div>
    </main>
  )
}
