import { useEffect, useRef } from 'react'
import type { BatchStatus, EnvironmentSummary } from './api'
import { BreakerLogo, Time } from './ui'

export type ConsoleMode = 'inspect' | 'live' | 'experiments'

export function Header({
  mode,
  onMode,
  environment,
  connected,
  sync,
  batch,
  experimentRunning,
  busy,
  refresh,
  reset,
}: {
  mode: ConsoleMode
  onMode: (mode: ConsoleMode) => void
  environment?: EnvironmentSummary
  connected: boolean
  sync: { timestamp: string; pulse: boolean }
  batch?: BatchStatus
  experimentRunning: boolean
  busy: boolean
  refresh: () => void
  reset: (flagsmith: boolean) => void
}) {
  const menuRef = useRef<HTMLDetailsElement>(null)
  const updated = sync.timestamp || environment?.updated_at
  const autoApprove = environment?.flags?.policy_auto_approve?.enabled ?? false
  const batchLive = batch?.state === 'running' || batch?.state === 'paused'

  useEffect(() => {
    function handleOutsideClick(event: MouseEvent) {
      if (menuRef.current?.open && !menuRef.current.contains(event.target as Node)) {
        menuRef.current.open = false
      }
    }
    document.addEventListener('click', handleOutsideClick)
    return () => document.removeEventListener('click', handleOutsideClick)
  }, [])

  function resetFromMenu(flagsmith: boolean) {
    if (menuRef.current) menuRef.current.open = false
    reset(flagsmith)
  }

  return (
    <header className="topbar">
      <div className="topbar-left">
        <div className="brand">
          <BreakerLogo />
          <span className="brand-wordmark">breaker</span>
        </div>
        <span
          className={`sse-pill ${connected ? 'sse-live' : 'sse-warn'}`}
          role="status"
          title={connected ? 'Connected to live SSE stream' : 'Reconnecting to SSE stream'}
        >
          <span className="sse-dot" aria-hidden="true" />
          <span>{connected ? 'Live' : 'Reconnecting'}</span>
        </span>
      </div>

      <nav className="mode-switcher" aria-label="Console mode">
        <button
          type="button"
          className="mode-tab"
          aria-pressed={mode === 'inspect'}
          onClick={() => onMode('inspect')}
        >
          Inspect &amp; Rules
        </button>
        <button
          type="button"
          className="mode-tab"
          aria-pressed={mode === 'live'}
          onClick={() => onMode('live')}
        >
          <span>Live Circuit</span>
          {batchLive && (
            <span
              className={`live-indicator ${batch?.state === 'paused' ? 'paused' : 'running'}`}
              aria-label={`Batch ${batch?.state}`}
            />
          )}
        </button>
        <button
          type="button"
          className="mode-tab"
          aria-pressed={mode === 'experiments'}
          onClick={() => onMode('experiments')}
        >
          <span>Experiments</span>
          {experimentRunning && (
            <span className="live-indicator running" role="img" aria-label="Experiment running" />
          )}
        </button>
      </nav>

      <div className="topbar-right">
        <div
          className={`approval-pill ${autoApprove ? 'autonomous' : 'human'}`}
          title={
            autoApprove
              ? 'policy_auto_approve is ON in Flagsmith: zero-collateral proposals auto-apply'
              : 'policy_auto_approve is OFF in Flagsmith: human approval required'
          }
        >
          <span className="pill-dot" aria-hidden="true" />
          <span>{autoApprove ? 'Approval: Autonomous' : 'Approval: Human'}</span>
        </div>

        <div className="sync-pill" data-pulse={sync.pulse} title="Last Flagsmith Edge sync">
          <span className="sync-dot" aria-hidden="true" />
          <span className="sync-label">Flagsmith</span>
          {updated && <Time value={updated} short />}
        </div>

        <details
          className="reset-menu"
          ref={menuRef}
          onKeyDown={event => {
            if (event.key === 'Escape' && menuRef.current?.open) {
              menuRef.current.open = false
              menuRef.current.querySelector('summary')?.focus()
            }
          }}
        >
          <summary className="btn btn-subtle">
            <span>Reset</span>
            <span aria-hidden="true">▾</span>
          </summary>
          <div className="menu-dropdown">
            <button type="button" disabled={busy} onClick={() => resetFromMenu(false)}>
              Reset Traces &amp; History
            </button>
            <button type="button" disabled={busy} onClick={() => resetFromMenu(true)}>
              Reset All + Flagsmith
            </button>
          </div>
        </details>

        <button
          type="button"
          className="btn btn-icon"
          disabled={busy}
          onClick={refresh}
          title="Refresh state"
          aria-label="Refresh state"
        >
          <svg width="15" height="15" viewBox="0 0 16 16" fill="none" aria-hidden="true">
            <path
              d="M13.65 6.35A5.5 5.5 0 1 0 14 9.5M14 3.5v3h-3"
              stroke="currentColor"
              strokeWidth="1.5"
              strokeLinecap="round"
              strokeLinejoin="round"
            />
          </svg>
        </button>
      </div>
    </header>
  )
}
