import { useEffect, useState } from 'react'
import type {
  AgentRun,
  BatchStatus,
  EnvironmentSummary,
  RunWithCalls,
  ToolCall,
  ToolVisibilityChange,
} from './api'
import { callAmount, callArgSummary, money, parseFlagConfig } from './ui'

function formatTripReason(call: ToolCall | null, trippedKillFlag: string | null): string {
  if (call && call.decision !== 'ALLOWED') {
    const snap = call.policy_snapshot_json as Record<string, unknown> | null
    const amt = callAmount(call)
    if (call.decision === 'BLOCKED_KILL_SWITCH') {
      return `Tripped · ${call.matched_flag ?? `tool_${call.tool_name}`} kill switch off`
    }
    if (snap && typeof snap.max_amount === 'number' && amt !== undefined) {
      return `Tripped · amount ${money(amt)} over ${money(snap.max_amount)} cap`
    }
    if (snap && Array.isArray(snap.blocked_envs) && snap.blocked_envs.length > 0) {
      return `Tripped · ${snap.blocked_envs.join(', ')} environment blocked`
    }
    if (snap && typeof snap.max_actions_per_run === 'number') {
      return `Tripped · exceeded ${snap.max_actions_per_run} actions/run`
    }
    return call.block_reason ? `Tripped · ${call.block_reason}` : 'Tripped · blocked by Flagsmith'
  }
  if (trippedKillFlag) {
    return `Tripped · ${trippedKillFlag} switched off`
  }
  return 'Closed · Guarding /mcp'
}

function summarizeFlagEvaluation(call: ToolCall | null, environment?: EnvironmentSummary, trippedKillFlag?: string | null): string {
  if (call) {
    const flag = call.matched_flag ?? `policy_${call.tool_name}`
    const seg = call.matched_segment ? ` (${call.matched_segment})` : ''
    return `Evaluated ${flag}${seg}`
  }
  if (trippedKillFlag) {
    return `${trippedKillFlag} · OFF`
  }
  const transferDefault = parseFlagConfig<{ max_amount?: number }>(environment?.flags?.policy_transfer_funds)
  if (transferDefault?.max_amount !== undefined) {
    return `Edge synced · cap ${money(transferDefault.max_amount)}`
  }
  return 'Edge document synced'
}

export function CircuitFlow({
  environment,
  batch,
  liveRuns,
  latestCall,
  lastRun,
  syncPulse,
  lastVisibilityChange,
}: {
  environment?: EnvironmentSummary
  batch?: BatchStatus
  liveRuns: RunWithCalls[]
  latestCall: ToolCall | null
  lastRun: AgentRun | null
  syncPulse: boolean
  toolsPulse: boolean
  lastVisibilityChange: { changes: ToolVisibilityChange[]; pulse: boolean } | null
}) {
  const fallbackRun = liveRuns.find(r => r.run_id === batch?.current_run_id) ?? liveRuns[liveRuns.length - 1]
  const fallbackCalls = fallbackRun?.calls ?? []
  const activeCall = latestCall ?? (fallbackCalls.length ? fallbackCalls[fallbackCalls.length - 1] : null)

  const matchingRun =
    (activeCall && liveRuns.find(r => r.run_id === activeCall.run_id)) ??
    (lastRun?.source === 'live' ? lastRun : undefined) ??
    fallbackRun

  // Detect any operator-tripped kill switch (excluding tool_modify_infra when its 20% rollout is the baseline default).
  const flags = environment?.flags ?? {}
  const infraRollout = environment?.overrides?.some(
    o => o.feature_name === 'tool_modify_infra' && o.segment_name === 'rollout_20_pct' && o.enabled,
  )
  const trippedKillFlag =
    Object.keys(flags).find(name => {
      if (!name.startsWith('tool_')) return false
      if (flags[name].enabled) return false
      if (name === 'tool_modify_infra' && infraRollout) return false
      return true
    }) ?? null

  const callBlocked = activeCall ? activeCall.decision !== 'ALLOWED' : false
  const callAllowed = activeCall ? activeCall.decision === 'ALLOWED' : false
  const switchOpen = callBlocked || Boolean(trippedKillFlag)
  const batchRunning = batch?.state === 'running'
  const batchPaused = batch?.state === 'paused'

  // Trigger the 300ms Tools flash when an allowed call arrives.
  const [toolsFlash, setToolsFlash] = useState(false)
  const activeCallId = activeCall?.id ?? null

  useEffect(() => {
    if (!activeCallId || !callAllowed) return
    setToolsFlash(true)
    const timer = setTimeout(() => setToolsFlash(false), 320)
    return () => clearTimeout(timer)
  }, [activeCallId, callAllowed])

  const activeAgentId =
    matchingRun?.agent_id ??
    (activeCall?.resolved_traits_json?.agent_id as string | undefined) ??
    ''
  const activeRecordId = matchingRun?.record_id ?? activeCall?.arguments_json?.record_id ?? ''

  const agentSub = activeAgentId
    ? batchRunning && matchingRun?.status === 'running'
      ? `${activeAgentId} · thinking…`
      : activeRecordId
        ? `${activeAgentId} · ${activeRecordId}`
        : activeAgentId
    : batchRunning
      ? 'Starting agent session…'
      : 'Idle · Ready'

  const breakerSub = formatTripReason(activeCall, trippedKillFlag)
  const flagsmithSub = summarizeFlagEvaluation(activeCall, environment, trippedKillFlag)
  const toolsSub = activeCall
    ? callBlocked
      ? 'Protected · bypassed'
      : `Executed ${activeCall.tool_name}`
    : 'Guarded upstream'

  const packetLabel = activeCall
    ? `${activeCall.tool_name}${callArgSummary(activeCall) ? ` ${callArgSummary(activeCall).split(' · ').pop()}` : ''}`
    : ''

  const removedTool = (lastVisibilityChange?.changes ?? []).find(c => !c.enabled)?.tool_name

  // Accessible live announcement for screen readers.
  const announcement = activeCall
    ? callBlocked
      ? `${activeCall.tool_name} blocked: ${breakerSub}`
      : `${activeCall.tool_name} allowed and executed upstream`
    : removedTool
      ? `Kill switch tripped: ${removedTool} removed from agent`
      : batchPaused
        ? 'Live batch paused'
        : 'Circuit ready and guarding /mcp'

  // Wire geometry in 1080x168 viewBox: 4 stations at x=120, 400, 680, 960; main wire y=66
  const wireTone = switchOpen ? 'var(--block)' : callAllowed ? 'var(--allow)' : 'var(--line-strong)'
  const leftWireTone = activeCall ? (callBlocked ? 'var(--block)' : 'var(--allow)') : 'var(--line-strong)'
  const rightWireTone = switchOpen ? 'var(--line)' : callAllowed ? 'var(--allow)' : 'var(--line-strong)'

  return (
    <section className="surface-panel circuit-hero" aria-label="Live circuit breaker">
      <div className="sr-only" aria-live="polite" role="status">
        {announcement}
      </div>

      <svg
        className="circuit-svg"
        viewBox="0 0 1080 184"
        role="img"
        aria-label="Circuit diagram from Agent through Breaker and Flagsmith to Tools"
      >
        {/* Main horizontal wire segments */}
        {/* Agent (120) -> Breaker left terminal (368) */}
        <line
          x1="136"
          y1="66"
          x2="366"
          y2="66"
          stroke={leftWireTone}
          strokeWidth="2"
          strokeLinecap="round"
          className="wire-seg"
        />
        {callAllowed && !switchOpen && (
          <line
            x1="136"
            y1="66"
            x2="366"
            y2="66"
            stroke="rgba(255,255,255,0.45)"
            strokeWidth="1.5"
            strokeDasharray="3 15"
            strokeLinecap="round"
            className="wire-current"
          />
        )}

        {/* Breaker right terminal (434) -> Flagsmith (680) */}
        <line
          x1="434"
          y1="66"
          x2="664"
          y2="66"
          stroke={rightWireTone}
          strokeWidth="2"
          strokeLinecap="round"
          strokeDasharray={switchOpen ? '5 6' : undefined}
          className="wire-seg"
        />
        {callAllowed && !switchOpen && (
          <line
            x1="434"
            y1="66"
            x2="664"
            y2="66"
            stroke="rgba(255,255,255,0.45)"
            strokeWidth="1.5"
            strokeDasharray="3 15"
            strokeLinecap="round"
            className="wire-current"
          />
        )}

        {/* Flagsmith (680) -> Tools (960) */}
        <line
          x1="696"
          y1="66"
          x2="944"
          y2="66"
          stroke={rightWireTone}
          strokeWidth="2"
          strokeLinecap="round"
          strokeDasharray={switchOpen ? '5 6' : undefined}
          className="wire-seg"
        />
        {callAllowed && !switchOpen && (
          <line
            x1="696"
            y1="66"
            x2="944"
            y2="66"
            stroke="rgba(255,255,255,0.45)"
            strokeWidth="1.5"
            strokeDasharray="3 15"
            strokeLinecap="round"
            className="wire-current"
          />
        )}

        {/* Policy signal link from Flagsmith down and over to Breaker switch */}
        <path
          d="M 680 82 L 680 108 L 400 108 L 400 86"
          fill="none"
          stroke={syncPulse ? 'var(--text)' : 'var(--line)'}
          strokeWidth="1.25"
          strokeDasharray="3 4"
          className="wire-seg"
        />

        {/* Quiet instrument tags */}
        <text
          x="400"
          y="96"
          textAnchor="middle"
          fill="var(--text-3)"
          fontSize="10.5"
          fontFamily="var(--font-mono)"
        >
          /mcp
        </text>
        <text
          x="680"
          y="42"
          textAnchor="middle"
          fill="var(--text-3)"
          fontSize="10.5"
          fontFamily="var(--font-mono)"
        >
          edge
        </text>

        {/* Escalation return path from Breaker back to Agent when blocked */}
        {callBlocked && activeCall && (
          <g className="escalation-path">
            <path
              d="M 372 80 C 330 114, 180 114, 134 80"
              fill="none"
              stroke="var(--hold)"
              strokeWidth="1.75"
              strokeDasharray="4 4"
            />
            <polygon points="130,76 140,78 135,86" fill="var(--hold)" />
            <g transform="translate(252, 116)">
              <rect
                x="-76"
                y="-11"
                width="152"
                height="22"
                rx="11"
                fill="#111317"
                stroke="rgba(245, 181, 71, 0.35)"
                strokeWidth="1"
              />
              <text
                x="0"
                y="4"
                textAnchor="middle"
                fill="var(--hold)"
                fontSize="11"
                fontWeight="600"
                fontFamily="var(--font-sans)"
              >
                Escalated to human
              </text>
            </g>
          </g>
        )}

        {/* Animated call packet (keyed on activeCall.id so every call animates cleanly) */}
        {activeCall && packetLabel && (
          <g
            key={activeCall.id}
            className={`call-packet ${callBlocked ? 'is-blocked' : 'is-allowed'}`}
          >
            <rect
              x="-88"
              y="-13"
              width="176"
              height="24"
              rx="12"
              fill="#171A1F"
              stroke={callBlocked ? 'var(--block)' : 'var(--allow)'}
              strokeWidth="1.25"
            />
            <circle
              cx="-74"
              cy="-1"
              r="3"
              fill={callBlocked ? 'var(--block)' : 'var(--allow)'}
            />
            <text
              x="-64"
              y="3"
              textAnchor="start"
              fill="var(--text)"
              fontSize="11"
              fontFamily="var(--font-mono)"
            >
              {packetLabel.length > 21 ? `${packetLabel.slice(0, 20)}…` : packetLabel}
            </text>
          </g>
        )}

        {/* Station 1: Agent */}
        <g transform="translate(120, 66)">
          <circle
            r="14"
            fill="var(--panel)"
            stroke={batchRunning ? 'var(--text)' : 'var(--line-strong)'}
            strokeWidth="1.75"
          />
          <circle
            r="4"
            fill={batchRunning ? 'var(--allow)' : batchPaused ? 'var(--hold)' : 'var(--text-3)'}
          />
        </g>

        {/* Station 2: Breaker mechanical switch */}
        <g transform="translate(400, 66)">
          {/* Left pivot terminal */}
          <circle
            cx="-34"
            cy="0"
            r="5"
            fill="var(--panel)"
            stroke={wireTone}
            strokeWidth="2"
          />
          {/* Right contact terminal */}
          <circle
            cx="34"
            cy="0"
            r="5"
            fill="var(--panel)"
            stroke={switchOpen ? 'var(--line-strong)' : wireTone}
            strokeWidth="2"
          />
          {/* Pivoting blade lever — rotates -35deg open around left pivot terminal */}
          <g transform="translate(-34, 0)">
            <g className={`switch-lever ${switchOpen ? 'is-open' : 'is-closed'}`}>
              <line
                x1="0"
                y1="0"
                x2="68"
                y2="0"
                stroke={switchOpen ? 'var(--block)' : 'var(--allow)'}
                strokeWidth="3.2"
                strokeLinecap="round"
              />
            </g>
          </g>
        </g>

        {/* Station 3: Flagsmith */}
        <g transform="translate(680, 66)">
          <circle
            r="14"
            fill="var(--panel)"
            stroke={syncPulse ? 'var(--text)' : 'var(--line-strong)'}
            strokeWidth="1.75"
          />
          <circle
            r="4"
            fill={trippedKillFlag ? 'var(--block)' : 'var(--allow)'}
          />
        </g>

        {/* Station 4: Tools */}
        <g transform="translate(960, 66)">
          <circle
            r="14"
            fill={toolsFlash ? 'var(--allow-bg)' : 'var(--panel)'}
            stroke={
              toolsFlash
                ? 'var(--allow)'
                : callBlocked
                  ? 'var(--line)'
                  : callAllowed
                    ? 'var(--allow)'
                    : 'var(--line-strong)'
            }
            strokeWidth="1.75"
            className="wire-seg"
          />
          <circle
            r="4"
            fill={callAllowed ? 'var(--allow)' : 'var(--text-3)'}
          />
        </g>

        {/* Station labels + one-line live state underneath */}
        {[
          { x: 120, title: 'Agent', sub: agentSub, tone: 'var(--text-2)' },
          {
            x: 400,
            title: 'Breaker',
            sub: breakerSub,
            tone: switchOpen ? 'var(--block)' : 'var(--text-2)',
          },
          { x: 680, title: 'Flagsmith', sub: flagsmithSub, tone: 'var(--text-2)' },
          {
            x: 960,
            title: 'Tools',
            sub: toolsSub,
            tone: callAllowed ? 'var(--allow)' : 'var(--text-2)',
          },
        ].map(station => (
          <g key={station.title} transform={`translate(${station.x}, 144)`}>
            <text
              x="0"
              y="0"
              textAnchor="middle"
              fill="var(--text)"
              fontSize="14"
              fontWeight="600"
              fontFamily="var(--font-sans)"
            >
              {station.title}
            </text>
            <text
              x="0"
              y="20"
              textAnchor="middle"
              fill={station.tone}
              fontSize="12"
              fontFamily="var(--font-sans)"
            >
              {station.sub.length > 34 ? `${station.sub.slice(0, 33)}…` : station.sub}
            </text>
          </g>
        ))}
      </svg>
    </section>
  )
}
