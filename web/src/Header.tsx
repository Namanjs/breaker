import { useRef, type ReactNode } from 'react'
import type { Batch, Environment, Flag } from './api'
import { Badge, DockedTools, money, Time } from './ui'

const switches = ['tool_lookup_order', 'tool_send_reply', 'tool_issue_refund', 'tool_cancel_order'] as const

function refundCap(flag?: Flag) {
  if (!flag?.enabled) return undefined
  try {
    const cap = JSON.parse(flag.string_value)?.max_refund_amount
    return typeof cap === 'number' ? money(cap) : undefined
  } catch {
    return undefined
  }
}

export function Header({ environment, error, connected, sync, batch, toolsPulse, busy, refresh, reset, status }: {
  environment?: Environment
  error: string
  connected: boolean
  sync: { timestamp: string; pulse: boolean }
  batch?: Batch
  toolsPulse: boolean
  busy: boolean
  refresh: () => void
  reset: (flagsmith: boolean) => void
  status: ReactNode
}) {
  const menu = useRef<HTMLDetailsElement>(null)
  const overrides = environment?.overrides ?? []
  const updated = sync.timestamp || environment?.updated_at
  const rollout = overrides.find(override => override.feature_name === 'tool_cancel_order' && override.segment_name === 'rollout_20_pct')
  const caps = [
    ['Default', refundCap(environment?.flags.policy_issue_refund)],
    ['VIP', refundCap(overrides.find(override => override.feature_name === 'policy_issue_refund' && override.segment_name === 'vip_customers'))],
    ['Standard', refundCap(overrides.find(override => override.feature_name === 'policy_issue_refund' && override.segment_name === 'standard_customers'))],
  ] as const

  function resetFromMenu(flagsmith: boolean) {
    if (menu.current) menu.current.open = false
    reset(flagsmith)
  }

  return (
    <header className="console-header">
      <div className="header-top">
        <div className="brand">
          <div className="brand-mark" aria-hidden="true"><i /><i /><i /></div>
          <div><h1>breaker</h1><p>Flagsmith MCP Gateway</p></div>
        </div>
        <div className="header-status">
          <span className={`connection ${connected ? 'green' : 'amber'}`} role="status">
            <i aria-hidden="true" />{connected ? 'Live' : 'Reconnecting'}
          </span>
          <div className="sync-state" data-pulse={sync.pulse}>
            <span className="sync-dot" aria-hidden="true" />
            <span>Flagsmith sync</span>
            {updated && <Time value={updated} short />}
          </div>
        </div>
        <div className="header-actions">
          <button disabled={busy} onClick={refresh}>Refresh</button>
          <details className="reset-menu" ref={menu} onKeyDown={event => {
            if (event.key === 'Escape' && menu.current?.open) {
              menu.current.open = false
              menu.current.querySelector('summary')?.focus()
            }
          }}>
            <summary className="button">Reset Demo <span aria-hidden="true">▾</span></summary>
            <div className="menu-items">
              <button disabled={busy} onClick={() => resetFromMenu(false)}>Reset Traces</button>
              <button disabled={busy} onClick={() => resetFromMenu(true)}>Reset All + Flagsmith</button>
            </div>
          </details>
        </div>
      </div>
      <div className="flag-strip" aria-label="Flagsmith state">
        {switches.map(name => {
          const flag = environment?.flags[name]
          const refund = name === 'tool_issue_refund'
          return (
            <div className="flag" key={name} data-refund={refund}>
              <div className="flag-heading">
                <span>{refund ? 'Refund Kill Switch' : {
                  tool_lookup_order: 'Lookup order',
                  tool_send_reply: 'Send reply',
                  tool_cancel_order: 'Cancel order',
                  tool_issue_refund: '',
                }[name]}</span>
                <Badge tone={flag ? (flag.enabled ? 'green' : refund ? 'red' : 'neutral') : 'neutral'}>
                  {flag ? (flag.enabled ? 'ON' : 'OFF') : '—'}
                </Badge>
                {name === 'tool_cancel_order' && rollout?.enabled && <Badge tone="amber">20% rollout</Badge>}
              </div>
              <code className="muted">{name}</code>
            </div>
          )
        })}
        <div className="flag caps">
          <div className="flag-heading"><span>Refund caps</span><code className="muted">policy_issue_refund</code></div>
          <div className="cap-values">
            {caps.some(([, cap]) => cap)
              ? caps.map(([label, cap]) => cap && <span key={label}>{label} <code>{cap}</code></span>)
              : <span className="muted">—</span>}
          </div>
        </div>
      </div>
      {status && <div className="header-feedback">{status}</div>}
      {error && <p className="header-error error" role="alert">{error}</p>}
      {batch && (batch.state === 'running' || batch.state === 'paused') && (
        <div className="agent-toolset" data-pulse={toolsPulse}>
          <span>Live Agent Toolset</span>
          <DockedTools tools={batch.active_tools} />
        </div>
      )}
    </header>
  )
}
