import { useState } from 'react'
import type { Batch, Run, ToolCall } from './api'
import { Badge, Decision, DockedTools, money, Time } from './ui'

export type BatchAction = 'run-batch' | 'pause' | 'resume' | 'stop'
export type Incident = { id: number; step: number; amount?: number; tier: string }

function Tier({ value }: { value: string }) {
  return <Badge tone={value === 'vip' ? 'sky' : 'neutral'}>{value.toUpperCase()}</Badge>
}

function CallRow({ call, tier, busy, onAttach }: {
  call: ToolCall
  tier: string
  busy: boolean
  onAttach: (incident: Incident) => void
}) {
  const isRefund = call.tool_name === 'issue_refund'
  const amount = isRefund ? call.arguments_json?.amount ?? call.resolved_traits_json?.order_amount : undefined
  const { order_id: order } = call.arguments_json ?? {}
  const args = [order, amount === undefined ? undefined : money(amount)].filter(Boolean).join(' · ')

  return (
    <li className="call">
      <div className="call-line">
        <span className="step mono">#{call.step_index}</span>
        <div className="call-tool">
          <code>{call.tool_name}{amount !== undefined && <span className="call-amount">({money(amount)})</span>}</code>
          {args && <code className="muted">{args}</code>}
        </div>
        <Decision value={call.decision} />
        {isRefund && (
          <button className="button-small draft-from-call" disabled={busy} onClick={() => onAttach({
            id: call.id, step: call.step_index, amount, tier,
          })}>Draft Rule from Call</button>
        )}
      </div>
      <details className="call-details">
        <summary>
          <span>Details</span>
          <span className="attribution">
            {call.matched_flag && <code>{call.matched_flag}</code>}
            {call.matched_segment && <code>{call.matched_segment}</code>}
          </span>
        </summary>
        {call.block_reason && <p className="error">{call.block_reason}</p>}
        <div className="call-json">
          {([
            ['Resolved traits', call.resolved_traits_json],
            ['Policy snapshot', call.policy_snapshot_json],
            ['Response', call.response_json],
          ] as const).map(([label, value]) => (
            <div key={label}><h4>{label}</h4><pre>{JSON.stringify(value, null, 2)}</pre></div>
          ))}
        </div>
      </details>
    </li>
  )
}

function Ticket({ run, busy, onAttach }: {
  run: Run
  busy: boolean
  onAttach: (incident: Incident) => void
}) {
  return (
    <article className="ticket">
      <header className="ticket-header">
        <div className="ticket-identity">
          <h3><code>{run.ticket_id}</code></h3>
          <span className="muted mono">{run.order_id}</span>
          <Tier value={run.customer_tier} />
          <Badge tone={run.status === 'escalated' ? 'amber' : run.status === 'error' ? 'red' : 'neutral'}>
            {run.status}
          </Badge>
        </div>
        <Time value={run.created_at} />
      </header>
      <blockquote>{run.customer_message}</blockquote>
      {run.calls?.length > 0
        ? <ol className="call-list">{run.calls.map(call => (
            <CallRow key={call.id} call={call} tier={run.customer_tier} busy={busy} onAttach={onAttach} />
          ))}</ol>
        : <p className="muted ticket-waiting">No tool calls recorded.</p>}
      {run.final_reply && (
        <footer className="agent-reply">
          <h4>Agent Reply</h4>
          <p>{run.final_reply}</p>
        </footer>
      )}
    </article>
  )
}

export function Activity({ runs, error, batch, batchError, busy, onAttach, onBatch }: {
  runs?: Run[]
  error: string
  batch?: Batch
  batchError: string
  busy: boolean
  onAttach: (incident: Incident) => void
  onBatch: (action: BatchAction, pace?: number) => void
}) {
  const [source, setSource] = useState<Run['source']>('seeded')
  const [pace, setPace] = useState(3000)
  const historical = runs?.filter(run => run.source === 'seeded').reverse()
  const visible = source === 'seeded' ? historical : runs?.filter(run => run.source === 'live')
  const isPaused = batch?.state === 'paused'
  const running = batch?.state === 'running'
  const active = isPaused || running
  const batchLabel = batch && (running
    ? `Running ${batch.current_ticket_index}/${batch.total_tickets}`
    : batch.state[0].toUpperCase() + batch.state.slice(1))

  return (
    <section className="activity panel" id="activity" aria-label="Agent activity">
      <div className="activity-top">
        <div className="activity-title">
          <h2>Agent activity</h2>
          {historical && source === 'seeded' && <span className="mono muted">
            {historical.length} tickets · {historical.reduce((sum, run) => sum + (run.calls?.length ?? 0), 0)} calls
          </span>}
          {source === 'live' && batchLabel && <Badge tone={isPaused ? 'amber' : running ? 'green' : batch?.state === 'error' ? 'red' : 'neutral'}>
            {batchLabel}
          </Badge>}
        </div>
        <nav className="trace-tabs" aria-label="Trace source">
          <button aria-pressed={source === 'seeded'} onClick={() => setSource('seeded')}>Historical Trace</button>
          <button aria-pressed={source === 'live'} onClick={() => setSource('live')}>Live Queue</button>
        </nav>
        {source === 'live' && (
          <div className="live-controls">
            <div className="batch-actions">
              <button className="button-primary" disabled={busy || active || !batch} onClick={() => onBatch('run-batch', pace)}>Run Live Batch</button>
              <select aria-label="Delay between tickets" value={pace} disabled={busy || active} onChange={event => setPace(Number(event.target.value))}>
                <option value={2000}>2s</option><option value={3000}>3s</option><option value={4000}>4s</option>
              </select>
              <button disabled={busy || !active} onClick={() => onBatch(isPaused ? 'resume' : 'pause')}>{isPaused ? 'Resume' : 'Pause'}</button>
              <button disabled={busy || !active} onClick={() => onBatch('stop')}>Stop</button>
              {active && batch && <span className="mono muted">Ticket {batch.current_ticket_index} / {batch.total_tickets}</span>}
            </div>
            {active && batch && <DockedTools tools={batch.active_tools} />}
            {(batchError || batch?.error) && <p className="error" role="alert">{batchError || batch?.error}</p>}
          </div>
        )}
      </div>
      <div className="trace-scroll">
        {error && <p className="empty error" role="alert">{error}</p>}
        {!error && !visible && <p className="empty">Loading traces…</p>}
        {!error && visible?.length === 0 && <p className="empty">
          {source === 'live' ? 'Run a live batch to see tickets and tool calls here.' : 'No historical traces are available.'}
        </p>}
        {visible?.map(run => <Ticket key={run.run_id} run={run} busy={busy} onAttach={onAttach} />)}
      </div>
    </section>
  )
}
