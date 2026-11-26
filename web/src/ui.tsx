import type { ReactNode } from 'react'
import type { FlagEval, ToolCall } from './api'

export const money = new Intl.NumberFormat('en-US', {
  style: 'currency',
  currency: 'USD',
  maximumFractionDigits: 2,
  minimumFractionDigits: 0,
}).format

const clockHM = new Intl.DateTimeFormat('en-US', {
  hour: '2-digit',
  minute: '2-digit',
  hourCycle: 'h23',
})

const clockHMS = new Intl.DateTimeFormat('en-US', {
  hour: '2-digit',
  minute: '2-digit',
  second: '2-digit',
  hourCycle: 'h23',
})

const dateFmt = new Intl.DateTimeFormat('en-US', {
  month: 'short',
  day: 'numeric',
  hour: '2-digit',
  minute: '2-digit',
  hourCycle: 'h23',
})

export function formatClock(value: string, includeSeconds = false): string {
  const instant = new Date(value)
  if (Number.isNaN(instant.getTime())) return value
  return (includeSeconds ? clockHMS : clockHM).format(instant)
}

export function Time({
  value,
  short = false,
  precise = false,
}: {
  value: string
  short?: boolean
  precise?: boolean
}) {
  const instant = new Date(value)
  const formatted = Number.isNaN(instant.getTime())
    ? value
    : precise
      ? clockHMS.format(instant)
      : short
        ? clockHM.format(instant)
        : dateFmt.format(instant)
  return (
    <time className="mono" dateTime={value} title={value}>
      {formatted}
    </time>
  )
}

export type StateTone = 'allow' | 'block' | 'hold' | 'muted'

export function StatusChip({
  tone = 'muted',
  label,
  icon,
  className = '',
  title,
}: {
  tone?: StateTone
  label: ReactNode
  icon?: ReactNode
  className?: string
  title?: string
}) {
  return (
    <span className={`status-chip tone-${tone} ${className}`.trim()} title={title}>
      {icon ?? <span className="status-dot" aria-hidden="true" />}
      <span>{label}</span>
    </span>
  )
}

export function MetaLine({
  items,
  className = '',
}: {
  items: Array<ReactNode | null | undefined | false>
  className?: string
}) {
  const clean = items.filter(item => item !== null && item !== undefined && item !== false && item !== '')
  return (
    <span className={`meta-line ${className}`.trim()}>
      {clean.map((item, index) => (
        <span key={index} className="meta-part">
          {index > 0 && <span className="meta-sep" aria-hidden="true">·</span>}
          <span>{item}</span>
        </span>
      ))}
    </span>
  )
}

export function decisionTone(value: string): StateTone {
  if (value === 'ALLOWED') return 'allow'
  if (value === 'CANCELLED_DOWNSTREAM') return 'muted'
  return 'block'
}

export function decisionLabel(
  value: string,
  detail?: {
    matchedFlag?: string | null
    toolName?: string
    response?: unknown
    blockReason?: string | null
  },
): string {
  if (value === 'ALLOWED') return 'Allowed'
  if (value === 'CANCELLED_DOWNSTREAM') return 'Cancelled'
  if (value === 'BLOCKED_KILL_SWITCH') return 'Blocked · Kill switch'
  if (value === 'BLOCKED_RATE_LIMIT') return 'Blocked · Rate limit'
  if (value === 'BLOCKED_EVALUATION_ERROR') return 'Blocked · Error'
  if (value === 'BLOCKED_REMOTE_CONFIG') {
    const resp =
      detail?.response && typeof detail.response === 'object'
        ? (detail.response as Record<string, unknown>)
        : undefined
    if (
      resp?.blocked_env !== undefined ||
      detail?.matchedFlag === 'policy_modify_infra' ||
      detail?.toolName === 'modify_infra'
    ) {
      return 'Blocked · Prod env'
    }
    if (
      resp?.max_amount !== undefined ||
      resp?.requested_amount !== undefined ||
      detail?.matchedFlag === 'policy_transfer_funds' ||
      detail?.toolName === 'transfer_funds'
    ) {
      return 'Blocked · Cap'
    }
    return 'Blocked · Policy'
  }
  return `Blocked · ${value.replace(/^BLOCKED_/, '').toLowerCase().replaceAll('_', ' ')}`
}

export function DecisionChip({
  value,
  matchedFlag,
  toolName,
  response,
  blockReason,
  compact = false,
}: {
  value: string
  matchedFlag?: string | null
  toolName?: string
  response?: unknown
  blockReason?: string | null
  compact?: boolean
}) {
  const tone = decisionTone(value)
  const label = compact
    ? value === 'ALLOWED'
      ? 'Allowed'
      : value === 'CANCELLED_DOWNSTREAM'
        ? 'Cancelled'
        : 'Blocked'
    : decisionLabel(value, { matchedFlag, toolName, response, blockReason })
  return <StatusChip tone={tone} label={label} />
}

export function RunStatusChip({ status }: { status: string }) {
  const tone: StateTone =
    status === 'completed'
      ? 'allow'
      : status === 'escalated'
        ? 'hold'
        : status === 'error' || status === 'blocked'
          ? 'block'
          : 'muted'
  const label =
    status === 'completed'
      ? 'Completed'
      : status === 'escalated'
        ? 'Escalated'
        : status === 'running'
          ? 'Running'
          : status === 'error'
            ? 'Error'
            : status.charAt(0).toUpperCase() + status.slice(1)
  return <StatusChip tone={tone} label={label} />
}

export function formatTier(tier: string): string {
  return tier.toLowerCase() === 'vip' ? 'VIP' : 'Standard'
}

export function parseFlagConfig<T extends Record<string, unknown>>(flag?: FlagEval): T | null {
  if (!flag) return null
  if (flag.value && typeof flag.value === 'object' && !Array.isArray(flag.value)) {
    return flag.value as T
  }
  const raw = flag.string_value?.trim()
  if (!raw || !raw.startsWith('{')) return null
  try {
    return JSON.parse(raw) as T
  } catch {
    return null
  }
}

export function callAmount(call: ToolCall): number | undefined {
  const argAmount = call.arguments_json?.amount
  if (typeof argAmount === 'number') return argAmount
  if (call.tool_name === 'transfer_funds') {
    const traitAmount = call.resolved_traits_json?.amount
    if (typeof traitAmount === 'number') return traitAmount
  }
  return undefined
}

export function callArgSummary(call: ToolCall): string {
  const args = call.arguments_json
  if (!args) return ''
  const parts: string[] = []
  if (args.record_id) parts.push(args.record_id)
  if (args.action) parts.push(args.action)
  const amt = callAmount(call)
  if (amt !== undefined && call.tool_name !== 'read_data' && call.tool_name !== 'send_message') {
    parts.push(money(amt))
  }
  if (call.tool_name === 'send_message' && args.task_id) {
    parts.push(args.task_id)
  }
  return parts.join(' · ')
}

export function BreakerLogo() {
  return (
    <svg className="brand-svg" width="24" height="24" viewBox="0 0 24 24" fill="none" aria-hidden="true">
      <rect x="1" y="1" width="22" height="22" rx="6" fill="#111317" stroke="#323840" strokeWidth="1.25" />
      <path d="M4 14.5H6.5M17.5 14.5H20" stroke="#7C838D" strokeWidth="1.5" strokeLinecap="round" />
      <circle cx="8" cy="14.5" r="1.9" fill="#3DD68C" />
      <circle cx="16" cy="14.5" r="1.9" fill="#7C838D" />
      <path d="M9.6 13.4L15.6 8.6" stroke="#ECEDEE" strokeWidth="1.9" strokeLinecap="round" />
    </svg>
  )
}

/* Temporary transition aliases until commits 2–4 replace each view */
export type Tone = 'neutral' | 'green' | 'amber' | 'red' | 'sky' | 'teal' | 'indigo'

export function Badge({ children, tone = 'neutral', className = '' }: {
  children: ReactNode
  tone?: Tone
  className?: string
}) {
  const mapped: StateTone =
    tone === 'green' ? 'allow' : tone === 'red' ? 'block' : tone === 'amber' ? 'hold' : 'muted'
  return <StatusChip tone={mapped} label={children} className={className} />
}

export function AgentBadge({ agentId }: { agentId: string }) {
  return <span className="mono meta-inline">{agentId}</span>
}

export function TierBadge({ tier }: { tier: string }) {
  return <span className="meta-inline">{formatTier(tier)}</span>
}

export function EnvBadge({ env }: { env: string }) {
  return <span className="mono meta-inline">{env.toLowerCase()}</span>
}

export function RunStatusBadge({ status }: { status: string }) {
  return <RunStatusChip status={status} />
}

export function Decision({
  value,
  matchedFlag,
  toolName,
  response,
  blockReason,
}: {
  value: string
  matchedFlag?: string | null
  toolName?: string
  response?: unknown
  blockReason?: string | null
}) {
  return (
    <DecisionChip
      value={value}
      matchedFlag={matchedFlag}
      toolName={toolName}
      response={response}
      blockReason={blockReason}
    />
  )
}
