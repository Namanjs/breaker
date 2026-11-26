import type { ReactNode } from 'react'

export const money = new Intl.NumberFormat('en-US', {
  style: 'currency', currency: 'USD', maximumFractionDigits: 2, minimumFractionDigits: 0,
}).format

const clock = new Intl.DateTimeFormat('en-US', {
  hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23',
})

const date = new Intl.DateTimeFormat('en-US', {
  month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hourCycle: 'h23',
})

export function Time({ value, short = false }: { value: string; short?: boolean }) {
  const instant = new Date(value)
  return (
    <time className="mono" dateTime={value} title={value}>
      {Number.isNaN(instant.getTime()) ? value : (short ? clock : date).format(instant)}
    </time>
  )
}

export function Badge({ children, tone = 'neutral' }: {
  children: ReactNode
  tone?: 'neutral' | 'green' | 'amber' | 'red' | 'sky'
}) {
  return <span className={`badge badge-${tone}`}>{children}</span>
}

export function Decision({ value }: { value: string }) {
  if (value === 'ALLOWED') return <Badge tone="green">ALLOWED</Badge>
  if (value === 'CANCELLED_DOWNSTREAM') return <Badge tone="amber">CANCELLED FOLLOW-UP</Badge>
  return <Badge tone="red">{value.replace('BLOCKED_', 'BLOCKED · ').replaceAll('_', ' ')}</Badge>
}

export function DockedTools({ tools }: { tools: string[] | null }) {
  return (
    <span className="tool-pills">
      {tools?.length ? tools.map(tool => <code key={tool}>{tool}</code>) : <span className="muted">No tools reported</span>}
    </span>
  )
}
