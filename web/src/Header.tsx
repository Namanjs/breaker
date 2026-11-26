import { MoreHorizontal, RefreshCw, RotateCcw, AlertTriangle } from 'lucide-react'
import { useEffect, useRef, useState, type KeyboardEvent } from 'react'
import type { BatchStatus, EnvironmentSummary } from './api'
import { BreakerLogo, Time } from './ui'

export type ConsoleMode = 'inspect' | 'live' | 'experiments'

const TABS: { id: ConsoleMode; label: string }[] = [
  { id: 'inspect', label: 'Inspect' },
  { id: 'live', label: 'Live' },
  { id: 'experiments', label: 'Experiments' },
]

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
  const [menuOpen, setMenuOpen] = useState(false)
  const [confirmFullReset, setConfirmFullReset] = useState(false)
  const menuWrapRef = useRef<HTMLDivElement>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const tabRefs = useRef<Array<HTMLButtonElement | null>>([])

  const updated = sync.timestamp || environment?.updated_at
  const autoApprove = environment?.flags?.policy_auto_approve?.enabled ?? false
  const batchLive = batch?.state === 'running' || batch?.state === 'paused'

  useEffect(() => {
    if (!menuOpen) return
    function handleOutsideClick(event: MouseEvent) {
      if (menuWrapRef.current && !menuWrapRef.current.contains(event.target as Node)) {
        setMenuOpen(false)
        setConfirmFullReset(false)
      }
    }
    function handleEscape(event: globalThis.KeyboardEvent) {
      if (event.key === 'Escape') {
        setMenuOpen(false)
        setConfirmFullReset(false)
        triggerRef.current?.focus()
      }
    }
    document.addEventListener('mousedown', handleOutsideClick)
    document.addEventListener('keydown', handleEscape)
    return () => {
      document.removeEventListener('mousedown', handleOutsideClick)
      document.removeEventListener('keydown', handleEscape)
    }
  }, [menuOpen])

  function handleTabKeyDown(event: KeyboardEvent<HTMLButtonElement>, index: number) {
    let nextIndex = index
    if (event.key === 'ArrowRight') nextIndex = (index + 1) % TABS.length
    else if (event.key === 'ArrowLeft') nextIndex = (index - 1 + TABS.length) % TABS.length
    else if (event.key === 'Home') nextIndex = 0
    else if (event.key === 'End') nextIndex = TABS.length - 1
    else return

    event.preventDefault()
    const next = TABS[nextIndex]
    onMode(next.id)
    tabRefs.current[nextIndex]?.focus()
  }

  function closeMenu() {
    setMenuOpen(false)
    setConfirmFullReset(false)
  }

  function runReset(flagsmith: boolean) {
    closeMenu()
    reset(flagsmith)
  }

  return (
    <header className="topbar">
      <div className="topbar-left">
        <div className="brand">
          <BreakerLogo />
          <span className="brand-wordmark">Breaker</span>
        </div>
      </div>

      <div className="topbar-center">
        <div className="mode-tabs" role="tablist" aria-label="Console views">
          {TABS.map((tab, index) => {
            const active = mode === tab.id
            const showDot =
              (tab.id === 'live' && batchLive) ||
              (tab.id === 'experiments' && experimentRunning)
            const dotTone =
              tab.id === 'live' && batch?.state === 'paused' ? 'hold' : 'allow'
            return (
              <button
                key={tab.id}
                ref={el => {
                  tabRefs.current[index] = el
                }}
                type="button"
                role="tab"
                id={`tab-${tab.id}`}
                aria-selected={active}
                tabIndex={active ? 0 : -1}
                className={`mode-tab ${active ? 'is-active' : ''}`}
                onClick={() => onMode(tab.id)}
                onKeyDown={event => handleTabKeyDown(event, index)}
              >
                <span>{tab.label}</span>
                {showDot && (
                  <span
                    className={`tab-live-dot tone-${dotTone}`}
                    aria-label={tab.id === 'live' ? `Batch ${batch?.state}` : 'Experiment running'}
                  />
                )}
              </button>
            )
          })}
        </div>
      </div>

      <div className="topbar-right">
        <div
          className="sync-status"
          role="status"
          data-pulse={sync.pulse || undefined}
          title={
            connected
              ? 'Connected to live event stream and synced with Flagsmith Edge'
              : 'Reconnecting to live event stream'
          }
        >
          <span
            className={`status-dot ${connected ? 'dot-allow' : 'dot-hold'}`}
            aria-hidden="true"
          />
          <span className="sync-text">
            {connected ? (
              <>
                Synced with Flagsmith
                {updated && (
                  <>
                    <span className="meta-sep" aria-hidden="true">·</span>
                    <Time value={updated} short />
                  </>
                )}
              </>
            ) : (
              'Reconnecting…'
            )}
          </span>
        </div>

        <span className="topbar-divider" aria-hidden="true" />

        <span
          className="approval-text"
          title={
            autoApprove
              ? 'policy_auto_approve is ON in Flagsmith: safe proposals auto-apply'
              : 'policy_auto_approve is OFF in Flagsmith: human sign-off required'
          }
        >
          {autoApprove ? 'Auto-approve' : 'Human approval'}
        </span>

        <div className="overflow-menu" ref={menuWrapRef}>
          <button
            ref={triggerRef}
            type="button"
            className="btn btn-icon"
            aria-label="Console actions"
            aria-haspopup="menu"
            aria-expanded={menuOpen}
            disabled={busy}
            onClick={() => {
              setMenuOpen(open => !open)
              setConfirmFullReset(false)
            }}
          >
            <MoreHorizontal size={16} strokeWidth={1.5} aria-hidden="true" />
          </button>

          {menuOpen && (
            <div className="menu-popover" role="menu" aria-label="Console actions">
              <button
                type="button"
                role="menuitem"
                className="menu-item"
                disabled={busy}
                onClick={() => {
                  closeMenu()
                  refresh()
                }}
              >
                <RefreshCw size={15} strokeWidth={1.5} aria-hidden="true" />
                <span>Refresh</span>
              </button>

              <button
                type="button"
                role="menuitem"
                className="menu-item"
                disabled={busy}
                onClick={() => runReset(false)}
              >
                <RotateCcw size={15} strokeWidth={1.5} aria-hidden="true" />
                <span>Reset traces &amp; history</span>
              </button>

              <div className="menu-divider" role="separator" />

              {!confirmFullReset ? (
                <button
                  type="button"
                  role="menuitem"
                  className="menu-item is-danger"
                  disabled={busy}
                  onClick={() => setConfirmFullReset(true)}
                >
                  <AlertTriangle size={15} strokeWidth={1.5} aria-hidden="true" />
                  <span>Reset all + Flagsmith</span>
                </button>
              ) : (
                <div className="menu-confirm">
                  <p className="menu-confirm-copy">
                    Reset Postgres traces and restore all Flagsmith flags to baseline?
                  </p>
                  <div className="menu-confirm-actions">
                    <button
                      type="button"
                      className="btn btn-danger btn-sm"
                      disabled={busy}
                      onClick={() => runReset(true)}
                    >
                      Confirm reset
                    </button>
                    <button
                      type="button"
                      className="btn btn-ghost btn-sm"
                      onClick={() => setConfirmFullReset(false)}
                    >
                      Cancel
                    </button>
                  </div>
                </div>
              )}
            </div>
          )}
        </div>
      </div>
    </header>
  )
}
