import type { ReactNode } from 'react'
import type { FlagEval, ToolCall } from './api'

export const money = new Intl.NumberFormat('en-US', {
  style: 'currency',
  currency: 'USD',
  maximumFractionDigits: 2,
  minimumFractionDigits: 0,
}).format

const clock = new Intl.DateTimeFormat('en-US', {
  hour: '2-digit',
  minute: '2-digit',
  second: '2-digit',
  hourCycle: 'h23',
})

const date = new Intl.DateTimeFormat('en-US', {
  month: 'short',
  day: 'numeric',
  hour: '2-digit',
  minute: '2-digit',
  hourCycle: 'h23',
})

export function Time({ value, short = false }: { value: string; short?: boolean }) {
  const instant = new Date(value)
  return (
    <time className="mono" dateTime={value} title={value}>
      {Number.isNaN(instant.getTime()) ? value : (short ? clock : date).format(instant)}
    </time>
  )
}

export type Tone = 'neutral' | 'green' | 'amber' | 'red' | 'sky' | 'teal' | 'indigo'

export function Badge({ children, tone = 'neutral', className = '' }: {
  children: ReactNode
  tone?: Tone
  className?: string
}) {
  return <span className={`badge badge-${tone} ${className}`.trim()}>{children}</span>
}

export function AgentBadge({ agentId }: { agentId: string }) {
  const tone: Tone = agentId === 'infra-bot' ? 'teal' : agentId === 'finance-bot' ? 'sky' : 'neutral'
  return <Badge tone={tone}>{agentId}</Badge>
}

export function TierBadge({ tier }: { tier: string }) {
  return <Badge tone={tier.toLowerCase() === 'vip' ? 'sky' : 'neutral'}>{tier.toUpperCase()}</Badge>
}

export function EnvBadge({ env }: { env: string }) {
  const lower = env.toLowerCase()
  return <Badge tone={lower === 'prod' ? 'amber' : 'neutral'}>{lower}</Badge>
}

export function RunStatusBadge({ status }: { status: string }) {
  const tone: Tone =
    status === 'completed' ? 'green'
      : status === 'escalated' ? 'amber'
        : status === 'running' ? 'sky'
          : status === 'error' ? 'red'
            : 'neutral'
  return <Badge tone={tone}>{status}</Badge>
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
  if (value === 'ALLOWED') return 'ALLOWED'
  if (value === 'CANCELLED_DOWNSTREAM') return 'CANCELLED FOLLOW-UP'
  if (value === 'BLOCKED_KILL_SWITCH') return 'BLOCKED · KILL SWITCH'
  if (value === 'BLOCKED_RATE_LIMIT') return 'BLOCKED · RATE LIMIT'
  if (value === 'BLOCKED_EVALUATION_ERROR') return 'BLOCKED · ERROR'
  if (value === 'BLOCKED_REMOTE_CONFIG') {
    const resp = (detail?.response && typeof detail.response === 'object')
      ? detail.response as Record<string, unknown>
      : undefined
    if (
      resp?.blocked_env !== undefined ||
      detail?.matchedFlag === 'policy_modify_infra' ||
      detail?.toolName === 'modify_infra'
    ) {
      return 'BLOCKED · ENV'
    }
    if (
      resp?.max_amount !== undefined ||
      resp?.requested_amount !== undefined ||
      detail?.matchedFlag === 'policy_transfer_funds' ||
      detail?.toolName === 'transfer_funds'
    ) {
      return 'BLOCKED · LIMIT'
    }
    return 'BLOCKED · POLICY'
  }
  return value.replace('BLOCKED_', 'BLOCKED · ').replaceAll('_', ' ')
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
  if (value === 'ALLOWED') return <Badge tone="green">ALLOWED</Badge>
  if (value === 'CANCELLED_DOWNSTREAM') return <Badge tone="amber">CANCELLED FOLLOW-UP</Badge>
  return (
    <Badge tone="red">
      {decisionLabel(value, { matchedFlag, toolName, response, blockReason })}
    </Badge>
  )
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
    <svg className="brand-svg" width="28" height="28" viewBox="0 0 28 28" fill="none" aria-hidden="true">
      <rect x="1" y="1" width="26" height="26" rx="7" fill="#101620" stroke="#222E40" strokeWidth="1.5" />
      <circle cx="8" cy="17" r="2.2" fill="#10B981" />
      <circle cx="20" cy="17" r="2.2" fill="#6366F1" />
      <path d="M9.8 15.6L18.5 9.8" stroke="#F1F5F9" strokeWidth="2.1" strokeLinecap="round" />
      <path d="M4.5 17H6M22 17H23.5" stroke="#64748B" strokeWidth="1.6" strokeLinecap="round" />
    </svg>
  )
}
