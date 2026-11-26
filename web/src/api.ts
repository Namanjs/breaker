export type FlagEval = {
  enabled: boolean
  value: unknown
  string_value: string
}

export type SegmentSummary = {
  id: number
  name: string
}

export type FeatureOverride = FlagEval & {
  feature_name: string
  segment_name: string
  priority: number
}

export type EnvironmentSummary = {
  project_id: number
  environment_id: number
  updated_at: string
  flags: Record<string, FlagEval>
  segments: SegmentSummary[]
  overrides: FeatureOverride[]
}

export type OpsRecord = {
  record_id: string
  kind: string
  owner_name: string
  tier: string
  env: string
  title: string
  amount: number
  transferred_amount: number
  status: string
}

export type ToolCallArgs = {
  record_id?: string
  amount?: number
  action?: string
  reason?: string
  task_id?: string
  message?: string
  channel?: string
}

export type ResolvedTraits = {
  agent_id?: string
  env?: string
  resource_kind?: string
  account_tier?: string
  amount?: number
  [key: string]: unknown
}

export type ToolCall = {
  id: number
  run_id: string
  step_index: number
  tool_name: string
  arguments_json: ToolCallArgs | null
  resolved_traits_json: ResolvedTraits | null
  decision: string
  block_reason: string | null
  matched_flag: string | null
  matched_segment: string | null
  policy_snapshot_json: unknown
  response_json: unknown
  created_at: string
}

export type AgentRun = {
  run_id: string
  source: 'seeded' | 'live'
  agent_id: string
  env: string
  record_id: string
  tier: string
  task_id: string
  request_message: string
  final_reply: string | null
  status: string
  created_at: string
}

export type RunWithCalls = AgentRun & {
  calls: ToolCall[]
}

export type BatchStatus = {
  state: 'idle' | 'running' | 'paused' | 'completed' | 'stopped' | 'error'
  current_ticket_index: number
  total_tasks: number
  current_run_id: string
  active_tools: string[] | null
  paused: boolean
  error: string
}

export type ToolVisibilityChange = {
  tool_name: string
  enabled: boolean
  flag_name: string
}

export type StreamEvent = {
  deployment_id?: number
  type: string
  run?: AgentRun
  batch_status?: BatchStatus
  active_tools?: string[]
  tool_call?: ToolCall
  updated_at?: string
  visibility_changes?: ToolVisibilityChange[]
}

export type PolicyOp = {
  type: 'upsert_segment_override' | 'set_environment_default' | 'remove_segment_override'
  feature_name: string
  segment_name?: string
  priority: number
  enabled: boolean
  remote_config?: unknown
}

export type PolicyProposal = {
  summary: string
  rationale: string
  ops: PolicyOp[]
}

export type DryRunItem = {
  call_id: number
  run_id: string
  task_id: string
  record_id: string
  step_index: number
  tool_name: string
  tier: string
  agent_id: string
  env: string
  requested_amount: number
  before_decision: string
  after_decision: string
  outcome: string
  matched_flag?: string
  before_segment?: string
  after_segment?: string
  reason?: string
  cancelled_by_step?: number
}

export type DryRunReport = {
  total_calls: number
  blocked_count: number
  cancelled_followups_count: number
  preserved_count: number
  unblocked_count: number
  still_blocked_count: number
  summary_line: string
  items: DryRunItem[]
}

export type GuardCheck = {
  name: string
  passed: boolean
  detail: string
}

export type AutoApproveAssessment = {
  flag_enabled: boolean
  eligible: boolean
  mode: 'autonomous_guard' | 'human_required'
  checks: GuardCheck[]
  reasons: string[]
  protected_blocked: number
  safe_tools_blocked: number
  target_blocked: number
}

export type PolicyDeployment = {
  id: number
  prompt: string
  summary: string
  rationale: string
  ops_json: PolicyOp[]
  before_snapshot_json: PolicyOp[]
  what_if_summary_json: DryRunReport | null
  status: 'applied' | 'rolled_back'
  approval_mode: string
  created_at: string
  rolled_back_at: string | null
}

export type ApplyResult = {
  before_ops: PolicyOp[]
  summary: EnvironmentSummary | null
  synced: boolean
}

export type DraftResponse = {
  proposal: PolicyProposal
  dry_run: DryRunReport
  environment: EnvironmentSummary
  auto_approve: AutoApproveAssessment
  auto_applied: boolean
  deployment?: PolicyDeployment
  apply_result?: ApplyResult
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
