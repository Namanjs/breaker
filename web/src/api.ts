export type Flag = { enabled: boolean; string_value: string }
export type Environment = {
  updated_at: string
  flags: Record<string, Flag>
  overrides: (Flag & { feature_name: string; segment_name: string; priority: number })[]
}

export type ToolCall = {
  id: number
  step_index: number
  tool_name: string
  arguments_json: { order_id?: string; amount?: number }
  decision: string
  matched_flag: string | null
  matched_segment: string | null
  block_reason: string | null
  resolved_traits_json: { order_amount?: number } | null
  policy_snapshot_json: unknown
  response_json: unknown
}

export type Run = {
  run_id: string
  ticket_id: string
  order_id: string
  customer_tier: string
  customer_message: string
  final_reply: string | null
  source: 'seeded' | 'live'
  status: string
  created_at: string
  calls: ToolCall[]
}

export type Batch = {
  state: 'idle' | 'running' | 'paused' | 'completed' | 'stopped' | 'error'
  current_ticket_index: number
  total_tickets: number
  active_tools: string[] | null
  error: string
}

export type StreamEvent = {
  type: string
  updated_at?: string
  batch_status?: Batch
  visibility_changes?: { tool_name: string; enabled: boolean }[]
}

export type PolicyOp = {
  type: 'upsert_segment_override' | 'set_environment_default' | 'remove_segment_override'
  feature_name: string
  segment_name?: string
  priority: number
  enabled: boolean
  remote_config?: unknown
}

export type Replay = {
  call_id: number
  ticket_id: string
  step_index: number
  tool_name: string
  customer_tier: string
  requested_amount: number
  before_decision: string
  after_decision: string
  before_segment?: string
  after_segment?: string
  matched_flag?: string
  reason?: string
}

export type DryRun = {
  total_calls: number
  blocked_count: number
  cancelled_followups_count: number
  preserved_count: number
  summary_line: string
  items: Replay[]
}

export type Draft = {
  proposal: { summary: string; rationale: string; ops: PolicyOp[] }
  dry_run: DryRun
}

export type Deployment = {
  id: number
  summary: string
  what_if_summary_json: DryRun | null
  status: 'applied' | 'rolled_back'
  created_at: string
  rolled_back_at: string | null
}

export async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const response = await fetch(`/api${path}`, init)
  const result = await response.json().catch(() => null)
  if (!response.ok) {
    throw new Error(result?.error ?? `Request failed (HTTP ${response.status}).`)
  }
  return result as T
}

export function post<T>(path: string, body?: object) {
  return request<T>(path, {
    method: 'POST',
    ...(body === undefined ? {} : {
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    }),
  })
}
