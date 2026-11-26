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

export type ExperimentVariantName = 'control' | 'strict' | 'balanced'

export type ExperimentVariantPolicy = {
  variant_name: ExperimentVariantName
  max_amount?: number
  blocked_envs?: string[]
  fallback_message: string
  max_actions_per_run?: number
}

export type ExperimentRunStatus = {
  state: 'idle' | 'running' | 'completed' | 'stopped' | 'error'
  completed: number
  total: number
  error?: string
}

export type VariantMetrics = {
  variant_name: ExperimentVariantName
  configured_split_pct: number
  actual_split_pct: number
  policy: ExperimentVariantPolicy
  runs: number
  calls: number
  transfer_calls: number
  allowed_count: number
  blocked_count: number
  escalated_count: number
  allowed_rate: number
  blocked_rate: number
  escalated_rate: number
  completed_tasks: number
  task_completion_rate: number
  dollars_allowed: number
  dollars_blocked: number
  vip_protected: number
  false_positives: number
  routine_blocked: number
}

export type ExperimentDryRunVariant = {
  variant_name: ExperimentVariantName
  percentage_allocation: number
  policy: ExperimentVariantPolicy
  blocked_count: number
  cancelled_followups_count: number
  preserved_count: number
  vip_regressions: number
  safe_tools_blocked: number
  dollar_exposure_prevented: number
  passes_safety_guard: boolean
  guard_checks: GuardCheck[]
  summary_line: string
}

export type ExperimentDryRunComparison = {
  variants: ExperimentDryRunVariant[]
  recommended_variant?: ExperimentVariantName
}

export type ExperimentOverview = {
  flag_name: 'experiment_transfer_policy'
  enabled: boolean
  traffic_mode: 'synthetic'
  traffic_label: string
  run_status: ExperimentRunStatus
  total_experiment_runs: number
  variants: VariantMetrics[]
  offline_comparison: ExperimentDryRunComparison
  recommended_winner: ExperimentVariantName | ''
  recommendation_reason: string
}

export type ExperimentEvent = {
  type: 'experiment_progress' | 'experiment_updated'
  experiment_status: ExperimentRunStatus
  deployment_id?: number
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
