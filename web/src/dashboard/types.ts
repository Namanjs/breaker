export type ToolDecision =
  | "ALLOWED"
  | "BLOCKED_REMOTE_CONFIG"
  | "BLOCKED_KILL_SWITCH"
  | "BLOCKED_RATE_LIMIT"
  | "BLOCKED_EVALUATION_ERROR";

export interface ToolCall {
  id: number;
  run_id: string;
  step_index: number;
  tool_name: string;
  arguments_json: Record<string, unknown>;
  resolved_traits_json: Record<string, unknown>;
  decision: ToolDecision;
  block_reason: string | null;
  matched_flag: string | null;
  matched_segment: string | null;
  policy_snapshot_json: unknown;
  response_json: unknown;
  dependency_kind?: string;
  depends_on_step?: number | null;
  policy_revision: string;
  created_at: string;
}

export interface RunWithCalls {
  run_id: string;
  source: string;
  agent_id: string;
  env: string;
  record_id: string;
  tier: string;
  task_id: string;
  request_message: string;
  final_reply: string | null;
  status: string;
  created_at: string;
  calls: ToolCall[];
}

export interface FlagEval {
  enabled: boolean;
  value: unknown;
  string_value: string;
}

export interface SegmentSummary {
  id: number;
  name: string;
}

export interface FeatureOverride extends FlagEval {
  feature_name: string;
  segment_name: string;
  priority: number;
}

export interface ToolInfo {
  name: string;
  description?: string;
  read_only_hint: boolean;
  input_schema?: { properties?: Record<string, { type?: string }> };
}

export interface EnvironmentSummary {
  tools?: ToolInfo[];
  project_id: number;
  environment_id: number;
  updated_at: string;
  flags: Record<string, FlagEval>;
  segments: SegmentSummary[];
  overrides: FeatureOverride[];
}

export interface PolicyOp {
  type: "set_environment_default" | "upsert_segment_override" | "remove_segment_override";
  feature_name: string;
  segment_name?: string;
  priority: number;
  enabled: boolean;
  remote_config?: Record<string, unknown> | null;
}

export interface DryRunItem {
  call_id: number;
  run_id: string;
  task_id: string;
  record_id: string;
  step_index: number;
  tool_name: string;
  agent_id: string;
  env: string;
  tier: string;
  requested_amount: number;
  before_decision: ToolDecision;
  policy_decision: ToolDecision;
  after_decision: ToolDecision;
  workflow_prediction: "WOULD_RUN" | "BLOCKED_BY_POLICY" | "CANCELLED_BY_DEPENDENCY" | "UNKNOWN_AFTER_BLOCK";
  outcome: "blocked" | "cancelled_followup" | "unknown_followup" | "preserved" | "unblocked" | "still_blocked";
  matched_flag?: string;
  before_segment?: string;
  after_segment?: string;
  reason?: string;
  dependency_kind?: string;
  depends_on_step?: number | null;
  cancelled_by_step?: number | null;
}

export interface DryRunReport {
  total_calls: number;
  blocked_count: number;
  cancelled_followups_count: number;
  unknown_followups_count: number;
  preserved_count: number;
  unblocked_count: number;
  still_blocked_count: number;
  summary_line: string;
  items: DryRunItem[];
}

export interface PolicyReview {
  id: number;
  prompt: string;
  summary: string;
  rationale: string;
  ops_json: PolicyOp[];
  baseline_env_revision: string;
  trace_fingerprint: string;
  reviewed_call_ids: number[];
  report_json: DryRunReport;
  report_hash: string;
  status: "pending" | "publishing" | "approved" | "superseded" | "rejected";
  proposed_by: string;
  author_authenticated: boolean;
  reviewed_by?: string | null;
  superseded_by_review_id?: number | null;
  deployment_id?: number | null;
  created_at: string;
  decided_at?: string | null;
}

export interface VerificationItem {
  call_id: number;
  run_id: string;
  tool_name: string;
  policy_revision: string;
  expected_decision?: ToolDecision;
  expected_flag?: string;
  observed_decision: ToolDecision;
  observed_flag?: string;
  upstream_error?: boolean;
  outcome: string;
}

export interface DeploymentVerification {
  deployment_id: number;
  review_id?: number | null;
  deployment_status: PolicyDeployment["status"];
  effective_policy_revision: string;
  status: "verified" | "regression_detected" | "out_of_scope_discrepancy" | "insufficient_evidence";
  truncated: boolean;
  post_deploy_calls_observed: number;
  matching_revision_calls: number;
  unattributed_calls: number;
  matching_attempts: number;
  blocked_count: number;
  unexpected_allows: number;
  unexpected_blocks: number;
  mismatched_blocks: number;
  out_of_scope_discrepancies: number;
  preserved_allowed_count: number;
  summary: string;
  evidence: VerificationItem[];
}

export interface PolicyDeployment {
  id: number;
  prompt: string;
  summary: string;
  rationale: string;
  ops_json: PolicyOp[];
  before_snapshot_json: PolicyOp[];
  what_if_summary_json: DryRunReport;
  status: "applied" | "publishing" | "rolled_back" | "failed";
  approval_mode: "human_approved" | "autonomous_guard";
  review_id?: number | null;
  proposed_by: string;
  approved_by: string;
  effective_policy_revision: string;
  published_at?: string | null;
  created_at: string;
  rolled_back_at: string | null;
}

// Verification is read from a separate endpoint and joined for display.
export type DeploymentWithVerification = PolicyDeployment & { verification?: DeploymentVerification };
