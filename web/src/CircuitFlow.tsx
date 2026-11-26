import type {
  AgentRun,
  BatchStatus,
  EnvironmentSummary,
  RunWithCalls,
  ToolCall,
  ToolVisibilityChange,
} from './api'
import {
  AgentBadge,
  Badge,
  callArgSummary,
  Decision,
  money,
  parseFlagConfig,
} from './ui'

const TOOL_ORDER = ['tool_read_data', 'tool_transfer_funds', 'tool_modify_infra', 'tool_send_message']

function orderedToolFlags(environment?: EnvironmentSummary): { flagName: string; toolName: string; enabled: boolean }[] {
  const flags = environment?.flags ?? {}
  const keys = Object.keys(flags).filter(name => name.startsWith('tool_'))
  keys.sort((a, b) => {
    const ia = TOOL_ORDER.indexOf(a)
    const ib = TOOL_ORDER.indexOf(b)
    if (ia !== -1 && ib !== -1) return ia - ib
    if (ia !== -1) return -1
    if (ib !== -1) return 1
    return a.localeCompare(b)
  })
  return keys.map(flagName => ({
    flagName,
    toolName: flagName.replace(/^tool_/, ''),
    enabled: flags[flagName].enabled,
  }))
}

function BreakerSwitchGraphic({ tripped }: { tripped: boolean }) {
  return (
    <svg
      className={`breaker-switch-svg ${tripped ? 'tripped' : 'closed'}`}
      viewBox="0 0 112 36"
      width="112"
      height="36"
      aria-label={tripped ? 'Circuit tripped open' : 'Circuit closed'}
    >
      <line x1="4" y1="22" x2="28" y2="22" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" />
      <line x1="84" y1="22" x2="108" y2="22" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" />
      <circle cx="30" cy="22" r="4" fill="#090D13" stroke="currentColor" strokeWidth="2.2" />
      <circle cx="82" cy="22" r="4" fill="#090D13" stroke="currentColor" strokeWidth="2.2" />
      {tripped ? (
        <>
          <path d="M33.5 19.5L74 6.5" stroke="#F43F5E" strokeWidth="2.8" strokeLinecap="round" />
          <path d="M77 12L82 15M79 8L85 9" stroke="#F59E0B" strokeWidth="1.4" strokeLinecap="round" opacity="0.85" />
        </>
      ) : (
        <line x1="34" y1="22" x2="78" y2="22" stroke="#10B981" strokeWidth="2.8" strokeLinecap="round" />
      )}
    </svg>
  )
}

function FlowArrow({ active, tripped }: { active: boolean; tripped: boolean }) {
  return (
    <div className={`circuit-arrow ${tripped ? 'tripped' : active ? 'active' : ''}`} aria-hidden="true">
      <svg width="24" height="16" viewBox="0 0 24 16" fill="none">
        <path
          d="M1 8H21M21 8L15 3M21 8L15 13"
          stroke="currentColor"
          strokeWidth="1.75"
          strokeLinecap="round"
          strokeLinejoin="round"
        />
      </svg>
    </div>
  )
}

function summarizePolicyRule(call: ToolCall | null, environment?: EnvironmentSummary): string {
  if (!call) {
    const flags = environment?.flags ?? {}
    const transferOff = flags.tool_transfer_funds && !flags.tool_transfer_funds.enabled
    if (transferOff) return 'tool_transfer_funds · OFF'
    return 'Awaiting evaluation'
  }
  const snap = call.policy_snapshot_json as Record<string, unknown> | null
  if (call.decision === 'BLOCKED_KILL_SWITCH') {
    return `${call.matched_flag ?? `tool_${call.tool_name}`} · OFF`
  }
  if (snap && typeof snap === 'object') {
    if (typeof snap.max_amount === 'number') {
      return `max_amount: ${money(snap.max_amount)}`
    }
    if (Array.isArray(snap.blocked_envs) && snap.blocked_envs.length > 0) {
      return `blocked_envs: [${snap.blocked_envs.join(', ')}]`
    }
    if (typeof snap.max_actions_per_run === 'number') {
      return `max_actions_per_run: ${snap.max_actions_per_run}`
    }
  }
  if (call.matched_flag) {
    const flag = environment?.flags?.[call.matched_flag]
    const cfg = parseFlagConfig<{ max_amount?: number; blocked_envs?: string[] }>(flag)
    if (cfg?.max_amount !== undefined) return `max_amount: ${money(cfg.max_amount)}`
    if (cfg?.blocked_envs?.length) return `blocked_envs: [${cfg.blocked_envs.join(', ')}]`
    return flag?.enabled ? 'enabled: true' : 'enabled: false'
  }
  return 'evaluated'
}

export function CircuitFlow({
  environment,
  batch,
  liveRuns,
  latestCall,
  lastRun,
  syncPulse,
  toolsPulse,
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
  // Resolve the active call & run from SSE first, falling back to latest live run in DB
  const fallbackRun = liveRuns.find(r => r.run_id === batch?.current_run_id) ?? liveRuns[liveRuns.length - 1]
  const fallbackCalls = fallbackRun?.calls ?? []
  const activeCall = latestCall ?? (fallbackCalls.length ? fallbackCalls[fallbackCalls.length - 1] : null)

  const matchingRun =
    (activeCall && liveRuns.find(r => r.run_id === activeCall.run_id)) ??
    (lastRun?.source === 'live' ? lastRun : undefined) ??
    fallbackRun

  const activeAgentId =
    matchingRun?.agent_id ??
    (activeCall?.resolved_traits_json?.agent_id as string | undefined) ??
    ''
  const activeTaskId = matchingRun?.task_id ?? ''
  const activeRecordId = matchingRun?.record_id ?? activeCall?.arguments_json?.record_id ?? ''
  const activeTier =
    (activeCall?.resolved_traits_json?.account_tier as string | undefined) ??
    matchingRun?.tier ??
    ''
  const activeEnv =
    (activeCall?.resolved_traits_json?.env as string | undefined) ??
    matchingRun?.env ??
    ''

  const toolFlags = orderedToolFlags(environment)
  const enabledToolNamesFromFlags = toolFlags.filter(t => t.enabled).map(t => t.toolName)

  const batchTools = batch?.active_tools && batch.active_tools.length > 0 ? batch.active_tools : null
  const agentTools = batchTools ?? enabledToolNamesFromFlags

  const removedChanges = (lastVisibilityChange?.changes ?? []).filter(c => !c.enabled)
  const removedToolNames = removedChanges.map(c => c.tool_name)
  const toolDroppedPulse = Boolean(lastVisibilityChange?.pulse && removedToolNames.length > 0) || toolsPulse

  const isBlocked = activeCall ? activeCall.decision !== 'ALLOWED' : false
  const isAllowed = activeCall ? activeCall.decision === 'ALLOWED' : false
  const rolloutOverride = environment?.overrides?.find(
    o => o.feature_name === 'tool_modify_infra' && o.segment_name === 'rollout_20_pct' && o.enabled,
  )

  const escalationMessage =
    activeCall?.block_reason ||
    (activeCall?.response_json &&
    typeof activeCall.response_json === 'object' &&
    'fallback_message' in activeCall.response_json
      ? String((activeCall.response_json as Record<string, unknown>).fallback_message)
      : '')

  return (
    <section className="circuit-panel" aria-label="Live Circuit Schematic">
      <div className="circuit-nodes">
        {/* Node 1: AI Agent */}
        <div className={`circuit-node node-agent ${toolDroppedPulse ? 'flash-rose' : ''}`}>
          <div className="node-kicker">
            <span className="node-index mono">01</span>
            <span>AI Agent</span>
          </div>
          <div className="node-main">
            {activeAgentId ? (
              <div className="node-agent-head">
                <AgentBadge agentId={activeAgentId} />
                {activeTaskId && <code className="muted">{activeTaskId}</code>}
              </div>
            ) : (
              <span className="node-idle">Idle · Ready</span>
            )}
            <div className="node-tool-pills">
              {agentTools.map(tool => (
                <code key={tool} className="mcp-tool-pill active">
                  {tool}
                </code>
              ))}
              {removedToolNames
                .filter(name => !agentTools.includes(name))
                .map(name => (
                  <code key={name} className="mcp-tool-pill removed" title="Removed via MCP tools/list_changed">
                    {name} · removed
                  </code>
                ))}
            </div>
          </div>
        </div>

        <FlowArrow active={Boolean(activeCall)} tripped={false} />

        {/* Node 2: Breaker Proxy */}
        <div className={`circuit-node node-breaker ${isBlocked ? 'is-tripped' : isAllowed ? 'is-allowed' : ''}`}>
          <div className="node-kicker">
            <span className="node-index mono">02</span>
            <span>Breaker Proxy</span>
            <code className="muted">/mcp</code>
          </div>
          <div className="node-main">
            {activeCall ? (
              <>
                <div className="node-call-sig">
                  <code className="call-fn">{activeCall.tool_name}</code>
                  <span className="mono muted">{callArgSummary(activeCall) || activeRecordId}</span>
                </div>
                {(activeTier || activeEnv) && (
                  <div className="node-traits">
                    {activeTier && <Badge tone={activeTier === 'vip' ? 'sky' : 'neutral'}>{activeTier}</Badge>}
                    {activeEnv && <Badge tone={activeEnv === 'prod' ? 'amber' : 'neutral'}>{activeEnv}</Badge>}
                  </div>
                )}
              </>
            ) : (
              <span className="node-idle">Waiting for MCP tool call</span>
            )}
            <div className="breaker-switch-wrap">
              <BreakerSwitchGraphic tripped={isBlocked} />
              <span className={`switch-state mono ${isBlocked ? 'rose' : isAllowed ? 'emerald' : 'muted'}`}>
                {isBlocked ? 'TRIPPED OPEN' : isAllowed ? 'CLOSED' : 'STANDBY'}
              </span>
            </div>
          </div>
        </div>

        <FlowArrow active={Boolean(activeCall)} tripped={isBlocked} />

        {/* Node 3: Flagsmith Engine */}
        <div className={`circuit-node node-flagsmith ${syncPulse ? 'flash-sky' : ''}`}>
          <div className="node-kicker">
            <span className="node-index mono">03</span>
            <span>Flagsmith Engine</span>
            <span className={`engine-pulse ${syncPulse ? 'active' : ''}`} aria-hidden="true" />
          </div>
          <div className="node-main">
            {activeCall ? (
              <>
                <div className="node-flag-match">
                  <code className="flag-name">{activeCall.matched_flag ?? '—'}</code>
                  <Badge tone={activeCall.matched_segment ? 'sky' : 'neutral'}>
                    {activeCall.matched_segment ?? 'default'}
                  </Badge>
                </div>
                <p className="node-rule-detail mono">{summarizePolicyRule(activeCall, environment)}</p>
              </>
            ) : (
              <>
                <span className="node-idle">Edge Document Synced</span>
                <p className="node-rule-detail mono">{summarizePolicyRule(null, environment)}</p>
              </>
            )}
          </div>
        </div>

        <FlowArrow active={isAllowed} tripped={isBlocked} />

        {/* Node 4: Real Tools */}
        <div className={`circuit-node node-upstream ${isBlocked ? 'is-bypassed' : isAllowed ? 'is-executed' : ''}`}>
          <div className="node-kicker">
            <span className="node-index mono">04</span>
            <span>Real Tools</span>
            <code className="muted">upstream</code>
          </div>
          <div className="node-main">
            {activeCall ? (
              isBlocked ? (
                <>
                  <Badge tone="red">PROTECTED · BYPASSED</Badge>
                  <p className="node-outcome-sub">Blocked before upstream execution</p>
                </>
              ) : (
                <>
                  <Badge tone="green">EXECUTED</Badge>
                  <p className="node-outcome-sub mono">
                    {activeCall.tool_name} ({activeRecordId || 'ok'})
                  </p>
                </>
              )
            ) : (
              <>
                <Badge tone="neutral">STANDBY</Badge>
                <p className="node-outcome-sub">Guarded by Breaker gateway</p>
              </>
            )}
          </div>
        </div>
      </div>

      {/* Amber Escalation Return Arrow when a call is blocked */}
      {isBlocked && activeCall && (
        <div className="escalation-return" role="status">
          <div className="escalation-arrow">
            <svg width="16" height="16" viewBox="0 0 16 16" fill="none" aria-hidden="true">
              <path
                d="M13 4v5a2 2 0 0 1-2 2H3m0 0l3-3m-3 3l3 3"
                stroke="currentColor"
                strokeWidth="1.6"
                strokeLinecap="round"
                strokeLinejoin="round"
              />
            </svg>
            <span className="mono">ESCALATED → AI AGENT</span>
          </div>
          <Decision
            value={activeCall.decision}
            matchedFlag={activeCall.matched_flag}
            toolName={activeCall.tool_name}
            response={activeCall.response_json}
            blockReason={activeCall.block_reason}
          />
          <span className="escalation-reason">
            {escalationMessage || 'Policy block guidance returned to agent.'}
          </span>
        </div>
      )}

      {/* Live Circuit Switches Strip */}
      <div className="circuit-switches" aria-label="Flagsmith tool circuit switches">
        <span className="switches-label">Tool Circuits</span>
        <div className="switches-list">
          {toolFlags.map(({ flagName, toolName, enabled }) => {
            const isInfraRollout = flagName === 'tool_modify_infra' && rolloutOverride
            const changedNow = lastVisibilityChange?.pulse &&
              lastVisibilityChange.changes.some(c => c.flag_name === flagName)
            return (
              <div
                key={flagName}
                className={`circuit-switch-pill ${enabled ? 'on' : 'off'} ${changedNow ? 'flash' : ''}`}
              >
                <span className="switch-dot" aria-hidden="true" />
                <code>{toolName}</code>
                {isInfraRollout && <span className="rollout-tag">20%</span>}
                <span className="switch-badge mono">{enabled ? 'ON' : 'TRIPPED OFF'}</span>
              </div>
            )
          })}
        </div>
      </div>
    </section>
  )
}
