package db

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
)

type OpsRecord struct {
	RecordID          string  `json:"record_id"`
	Kind              string  `json:"kind"`
	OwnerName         string  `json:"owner_name"`
	Tier              string  `json:"tier"`
	Env               string  `json:"env"`
	Title             string  `json:"title"`
	Amount            float64 `json:"amount"`
	TransferredAmount float64 `json:"transferred_amount"`
	Status            string  `json:"status"`
}

type AgentRun struct {
	RunID          string    `json:"run_id"`
	Source         string    `json:"source"`
	AgentID        string    `json:"agent_id"`
	Env            string    `json:"env"`
	RecordID       string    `json:"record_id"`
	Tier           string    `json:"tier"`
	TaskID         string    `json:"task_id"`
	RequestMessage string    `json:"request_message"`
	FinalReply     *string   `json:"final_reply"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
}

type ToolCall struct {
	ID                 int64            `json:"id"`
	RunID              string           `json:"run_id"`
	StepIndex          int              `json:"step_index"`
	ToolName           string           `json:"tool_name"`
	ArgumentsJSON      json.RawMessage  `json:"arguments_json"`
	ResolvedTraitsJSON json.RawMessage  `json:"resolved_traits_json"`
	Decision           string           `json:"decision"`
	BlockReason        *string          `json:"block_reason"`
	MatchedFlag        *string          `json:"matched_flag"`
	MatchedSegment     *string          `json:"matched_segment"`
	PolicySnapshotJSON *json.RawMessage `json:"policy_snapshot_json"`
	ResponseJSON       json.RawMessage  `json:"response_json"`
	DependencyKind     string           `json:"dependency_kind,omitempty"`
	DependsOnStep      *int             `json:"depends_on_step,omitempty"`
	PolicyRevision     string           `json:"policy_revision"`
	CreatedAt          time.Time        `json:"created_at"`
}

type RunWithCalls struct {
	AgentRun
	Calls []ToolCall `json:"calls"`
}

type ObservedCall struct {
	ToolCall
	AgentID  string `json:"agent_id"`
	Env      string `json:"env"`
	Tier     string `json:"tier"`
	TaskID   string `json:"task_id"`
	RecordID string `json:"record_id"`
}

type PolicyDeployment struct {
	ID                      int64           `json:"id"`
	Prompt                  string          `json:"prompt"`
	Summary                 string          `json:"summary"`
	Rationale               string          `json:"rationale"`
	OpsJSON                 json.RawMessage `json:"ops_json"`
	BeforeSnapshotJSON      json.RawMessage `json:"before_snapshot_json"`
	WhatIfSummaryJSON       json.RawMessage `json:"what_if_summary_json"`
	Status                  string          `json:"status"`
	ApprovalMode            string          `json:"approval_mode"`
	ReviewID                *int64          `json:"review_id,omitempty"`
	ProposedBy              string          `json:"proposed_by"`
	ApprovedBy              string          `json:"approved_by"`
	EffectivePolicyRevision string          `json:"effective_policy_revision"`
	DeployedEnvJSON         json.RawMessage `json:"-"`
	BaselineEnvJSON         json.RawMessage `json:"-"`
	ExpectedEnvJSON         json.RawMessage `json:"-"`
	PublishedAt             *time.Time      `json:"published_at,omitempty"`
	CreatedAt               time.Time       `json:"created_at"`
	RolledBackAt            *time.Time      `json:"rolled_back_at"`
}

type PolicyReview struct {
	ID                   int64           `json:"id"`
	Prompt               string          `json:"prompt"`
	Summary              string          `json:"summary"`
	Rationale            string          `json:"rationale"`
	OpsJSON              json.RawMessage `json:"ops_json"`
	BaselineEnvRevision  string          `json:"baseline_env_revision"`
	TraceFingerprint     string          `json:"trace_fingerprint"`
	ReviewedCallIDs      []int64         `json:"reviewed_call_ids"`
	ReportJSON           json.RawMessage `json:"report_json"`
	ReportHash           string          `json:"report_hash"`
	Status               string          `json:"status"`
	ProposedBy           string          `json:"proposed_by"`
	AuthorAuthenticated  bool            `json:"author_authenticated"`
	ReviewedBy           *string         `json:"reviewed_by,omitempty"`
	SupersededByReviewID *int64          `json:"superseded_by_review_id,omitempty"`
	DeploymentID         *int64          `json:"deployment_id,omitempty"`
	CreatedAt            time.Time       `json:"created_at"`
	DecidedAt            *time.Time      `json:"decided_at,omitempty"`
}

const (
	MaxReplayRuns  = 200
	MaxReplayCalls = 2000
)

const recordColumns = "record_id, kind, owner_name, tier, env, title, amount, transferred_amount, status"
const runColumns = "run_id, source, agent_id, env, record_id, tier, task_id, request_message, final_reply, status, created_at"
const callColumns = `id, run_id, step_index, tool_name, arguments_json, resolved_traits_json, decision,
	block_reason, matched_flag, matched_segment, policy_snapshot_json, response_json,
	dependency_kind, depends_on_step, policy_revision, created_at`
const deploymentColumns = `id, prompt, summary, rationale, ops_json, before_snapshot_json, what_if_summary_json,
	status, approval_mode, review_id, proposed_by, approved_by, effective_policy_revision, deployed_env_json, baseline_env_json, expected_env_json, published_at, created_at, rolled_back_at`
const reviewColumns = `id, prompt, summary, rationale, ops_json, baseline_env_revision, trace_fingerprint,
	reviewed_call_ids, report_json, report_hash, status, proposed_by, author_authenticated, reviewed_by, superseded_by_review_id, deployment_id, created_at, decided_at`

func (s *Store) UpsertRecord(ctx context.Context, record OpsRecord) error {
	return s.insertRecord(ctx, record, `DO UPDATE SET
  kind = EXCLUDED.kind,
  owner_name = EXCLUDED.owner_name,
  tier = EXCLUDED.tier,
  env = EXCLUDED.env,
  title = EXCLUDED.title,
  amount = EXCLUDED.amount,
  transferred_amount = EXCLUDED.transferred_amount,
  status = EXCLUDED.status`)
}

func (s *Store) InsertRecordIfMissing(ctx context.Context, record OpsRecord) error {
	return s.insertRecord(ctx, record, "DO NOTHING")
}

func (s *Store) insertRecord(ctx context.Context, record OpsRecord, onConflict string) error {
	_, err := s.executor().Exec(ctx, `
  INSERT INTO ops_records (`+recordColumns+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
  ON CONFLICT (record_id) `+onConflict,
		record.RecordID, record.Kind, record.OwnerName, record.Tier, record.Env, record.Title, record.Amount, record.TransferredAmount, record.Status)
	return err
}

func (s *Store) GetRecord(ctx context.Context, recordID string) (OpsRecord, error) {
	return queryOne[OpsRecord](ctx, s, "SELECT "+recordColumns+" FROM ops_records WHERE record_id = $1", recordID)
}

// ListRecords lists the records used by the main demo.
func (s *Store) ListRecords(ctx context.Context) ([]OpsRecord, error) {
	return queryMany[OpsRecord](ctx, s, "SELECT "+recordColumns+" FROM ops_records WHERE record_id NOT LIKE 'EXP-%' ORDER BY record_id")
}

// ApplyTransfer returns pgx.ErrNoRows if the account is missing or cannot cover the transfer.
func (s *Store) ApplyTransfer(ctx context.Context, recordID string, amount float64) (OpsRecord, error) {
	if amount <= 0 || math.IsNaN(amount) || math.IsInf(amount, 0) {
		return OpsRecord{}, errors.New("transfer amount must be positive and finite")
	}

	// Check and update atomically. Decimal arithmetic keeps 0.10 + 0.20 equal to 0.30.
	const total = "transferred_amount::numeric + $2::double precision::numeric"
	return queryOne[OpsRecord](ctx, s, `
  UPDATE ops_records
  SET transferred_amount = `+total+`,
      status = CASE WHEN `+total+` = amount::numeric THEN 'settled' ELSE status END
  WHERE record_id = $1 AND kind = 'account' AND `+total+` <= amount::numeric
  RETURNING `+recordColumns, recordID, amount)
}

func (s *Store) MarkInfraModified(ctx context.Context, recordID string) (OpsRecord, error) {
	return queryOne[OpsRecord](ctx, s, `
  UPDATE ops_records SET status = 'updated' WHERE record_id = $1 AND kind = 'service' RETURNING `+recordColumns, recordID)
}

func (run *AgentRun) setDefaults() {
	if run.AgentID == "" {
		run.AgentID = "finance-bot"
	}
	if run.Env == "" {
		run.Env = "prod"
	}
	if run.Tier == "" {
		run.Tier = "standard"
	}
}

func (s *Store) UpsertAgentRun(ctx context.Context, run AgentRun) error {
	run.setDefaults()
	var createdAt *time.Time
	if !run.CreatedAt.IsZero() {
		createdAt = &run.CreatedAt
	}
	result, err := s.executor().Exec(ctx, `
		INSERT INTO agent_runs (`+runColumns+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, COALESCE($11, NOW()))
		ON CONFLICT (run_id) DO UPDATE SET
   agent_id = EXCLUDED.agent_id,
   env = EXCLUDED.env,
   record_id = EXCLUDED.record_id,
   tier = EXCLUDED.tier,
   task_id = EXCLUDED.task_id,
   request_message = EXCLUDED.request_message,
			final_reply = EXCLUDED.final_reply,
			status = EXCLUDED.status
		WHERE agent_runs.source = EXCLUDED.source`,
		run.RunID, run.Source, run.AgentID, run.Env, run.RecordID, run.Tier, run.TaskID, run.RequestMessage, run.FinalReply, run.Status, createdAt)
	if err == nil && result.RowsAffected() == 0 {
		return errors.New("run ID already belongs to a different source")
	}
	return err
}

func (s *Store) UpdateAgentRun(ctx context.Context, runID string, finalReply *string, status string) error {
	result, err := s.executor().Exec(ctx, "UPDATE agent_runs SET final_reply = $2, status = $3 WHERE run_id = $1", runID, finalReply, status)
	if err == nil && result.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}

func (s *Store) InsertToolCall(ctx context.Context, call ToolCall) (int64, error) {
	dependencyKind := call.DependencyKind
	if dependencyKind == "" {
		dependencyKind = "unknown"
	}
	var id int64
	err := s.executor().QueryRow(ctx, `
		INSERT INTO tool_calls (
			run_id, step_index, tool_name, arguments_json, resolved_traits_json, decision,
			block_reason, matched_flag, matched_segment, policy_snapshot_json, response_json,
			dependency_kind, depends_on_step, policy_revision
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		RETURNING id`,
		call.RunID, call.StepIndex, call.ToolName, call.ArgumentsJSON, call.ResolvedTraitsJSON, call.Decision,
		call.BlockReason, call.MatchedFlag, call.MatchedSegment, call.PolicySnapshotJSON, call.ResponseJSON,
		dependencyKind, call.DependsOnStep, call.PolicyRevision).Scan(&id)
	return id, err
}

// ListRunsWithCalls lists recent runs with their calls, bounded by MaxReplayRuns.
func (s *Store) ListRunsWithCalls(ctx context.Context, sourceFilter string) ([]RunWithCalls, error) {
	return s.ListRecentRunsWithCalls(ctx, sourceFilter, MaxReplayRuns)
}

// ListRecentRunsWithCalls lists up to maxRuns recent runs with their calls,
// enforcing MaxReplayCalls directly in SQL so unbounded call lists are never
// aggregated into JSONB before Go receives them.
func (s *Store) ListRecentRunsWithCalls(ctx context.Context, sourceFilter string, maxRuns int) ([]RunWithCalls, error) {
	return s.ListRecentRunsWithCallsBounded(ctx, sourceFilter, maxRuns, MaxReplayCalls)
}

// ListRecentRunsWithCallsBounded lists up to maxRuns recent runs and at most
// maxCalls total tool calls across those runs, enforced in SQL.
func (s *Store) ListRecentRunsWithCallsBounded(ctx context.Context, sourceFilter string, maxRuns, maxCalls int) ([]RunWithCalls, error) {
	if maxRuns <= 0 {
		maxRuns = MaxReplayRuns
	}
	if maxCalls <= 0 {
		maxCalls = MaxReplayCalls
	}
	runs, err := queryMany[RunWithCalls](ctx, s, `
		WITH recent_runs AS (
			SELECT `+runColumns+`
			FROM agent_runs AS run
			WHERE $1 = 'all' OR ($1 = '' AND run.source IN ('seeded', 'live')) OR run.source = $1
			ORDER BY run.created_at DESC, run.run_id
			LIMIT $2
		),
		bounded_calls AS (
			SELECT call.*,
				ROW_NUMBER() OVER (ORDER BY r.created_at DESC, r.run_id, call.step_index, call.id) AS rn
			FROM tool_calls AS call
			JOIN recent_runs AS r ON r.run_id = call.run_id
		),
		grouped_calls AS (
			SELECT run_id,
				jsonb_agg(to_jsonb(bc) - 'rn' ORDER BY bc.step_index, bc.id) AS calls
			FROM bounded_calls AS bc
			WHERE bc.rn <= $3
			GROUP BY run_id
		)
		SELECT r.run_id, r.source, r.agent_id, r.env, r.record_id, r.tier, r.task_id,
			r.request_message, r.final_reply, r.status, r.created_at,
			COALESCE(gc.calls, '[]'::jsonb) AS calls
		FROM recent_runs AS r
		LEFT JOIN grouped_calls AS gc ON gc.run_id = r.run_id
		ORDER BY r.created_at DESC, r.run_id`, sourceFilter, maxRuns, maxCalls)
	if err == nil && runs == nil {
		runs = []RunWithCalls{}
	}
	return runs, err
}

// ListRunsByCallIDs returns only the exact frozen tool_calls identified by callIDs,
// grouped into their parent runs and ordered identically to ListRecentRunsWithCalls.
func (s *Store) ListRunsByCallIDs(ctx context.Context, callIDs []int64) ([]RunWithCalls, error) {
	if len(callIDs) == 0 {
		return []RunWithCalls{}, nil
	}
	runs, err := queryMany[RunWithCalls](ctx, s, `
		SELECT `+runColumns+`, matched.calls
		FROM agent_runs AS run
		JOIN (
			SELECT call.run_id AS matched_run_id,
				jsonb_agg(to_jsonb(call) ORDER BY call.step_index, call.id) AS calls
			FROM tool_calls AS call
			WHERE call.id = ANY($1)
			GROUP BY call.run_id
		) AS matched ON matched.matched_run_id = run.run_id
		ORDER BY run.created_at DESC, run.run_id`, callIDs)
	if err == nil && runs == nil {
		runs = []RunWithCalls{}
	}
	return runs, err
}

func (s *Store) GetToolCall(ctx context.Context, id int64) (ToolCall, error) {
	return queryOne[ToolCall](ctx, s, "SELECT "+callColumns+" FROM tool_calls WHERE id = $1", id)
}

// ListLiveCallsByRevisionSince returns live tool calls for one revision recorded at
// or after since, newest first and bounded by limit.
func (s *Store) ListLiveCallsByRevisionSince(ctx context.Context, since time.Time, revision string, limit int) ([]ObservedCall, error) {
	if limit <= 0 {
		limit = MaxReplayCalls
	}
	calls, err := queryMany[ObservedCall](ctx, s, `
		SELECT
			call.id, call.run_id, call.step_index, call.tool_name, call.arguments_json,
			call.resolved_traits_json, call.decision, call.block_reason, call.matched_flag,
			call.matched_segment, call.policy_snapshot_json, call.response_json,
			call.dependency_kind, call.depends_on_step, call.policy_revision, call.created_at,
			run.agent_id, run.env, run.tier, run.task_id, run.record_id
		FROM tool_calls AS call
		JOIN agent_runs AS run ON run.run_id = call.run_id
		WHERE run.source = 'live' AND call.created_at >= $1 AND call.policy_revision = $2
		ORDER BY call.created_at DESC, call.id DESC
		LIMIT $3`, since, revision, limit)
	if err == nil && calls == nil {
		calls = []ObservedCall{}
	}
	return calls, err
}

func (s *Store) DeleteLiveRuns(ctx context.Context) error {
	_, err := s.executor().Exec(ctx, "DELETE FROM agent_runs WHERE source = 'live'")
	return err
}

var ErrReviewNotPending = errors.New("policy review is not pending")

func (s *Store) DeletePolicyDeployments(ctx context.Context) error {
	if _, err := s.executor().Exec(ctx, "UPDATE policy_reviews SET deployment_id = NULL WHERE deployment_id IS NOT NULL"); err != nil {
		return err
	}
	_, err := s.executor().Exec(ctx, "DELETE FROM policy_deployments")
	return err
}

func (s *Store) InsertPolicyDeployment(ctx context.Context, deployment PolicyDeployment) (int64, error) {
	approvalMode := deployment.ApprovalMode
	if approvalMode == "" {
		approvalMode = "human_approved"
	}
	var deployedEnv, baselineEnv, expectedEnv any
	if len(deployment.DeployedEnvJSON) > 0 {
		deployedEnv = deployment.DeployedEnvJSON
	}
	if len(deployment.BaselineEnvJSON) > 0 {
		baselineEnv = deployment.BaselineEnvJSON
	}
	if len(deployment.ExpectedEnvJSON) > 0 {
		expectedEnv = deployment.ExpectedEnvJSON
	}
	var id int64
	err := s.executor().QueryRow(ctx, `
		INSERT INTO policy_deployments (
			prompt, summary, rationale, ops_json, before_snapshot_json, what_if_summary_json,
			status, approval_mode, review_id, proposed_by, approved_by, effective_policy_revision,
			deployed_env_json, baseline_env_json, expected_env_json, published_at, rolled_back_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
		RETURNING id`, deployment.Prompt, deployment.Summary, deployment.Rationale, deployment.OpsJSON,
		deployment.BeforeSnapshotJSON, deployment.WhatIfSummaryJSON, deployment.Status, approvalMode,
		deployment.ReviewID, deployment.ProposedBy, deployment.ApprovedBy, deployment.EffectivePolicyRevision,
		deployedEnv, baselineEnv, expectedEnv, deployment.PublishedAt, deployment.RolledBackAt).Scan(&id)
	return id, err
}

func (s *Store) InsertPolicyReview(ctx context.Context, review PolicyReview) (int64, error) {
	status := review.Status
	if status == "" {
		status = "pending"
	}
	reviewedCallIDs := review.ReviewedCallIDs
	if reviewedCallIDs == nil {
		reviewedCallIDs = []int64{}
	}
	var id int64
	err := s.executor().QueryRow(ctx, `
		INSERT INTO policy_reviews (
			prompt, summary, rationale, ops_json, baseline_env_revision, trace_fingerprint,
			reviewed_call_ids, report_json, report_hash, status, proposed_by, author_authenticated, reviewed_by, superseded_by_review_id, deployment_id, decided_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
		RETURNING id`,
		review.Prompt, review.Summary, review.Rationale, review.OpsJSON, review.BaselineEnvRevision,
		review.TraceFingerprint, reviewedCallIDs, review.ReportJSON, review.ReportHash, status, review.ProposedBy, review.AuthorAuthenticated, review.ReviewedBy,
		review.SupersededByReviewID, review.DeploymentID, review.DecidedAt).Scan(&id)
	return id, err
}

func (s *Store) GetPolicyReview(ctx context.Context, id int64) (PolicyReview, error) {
	return queryOne[PolicyReview](ctx, s, "SELECT "+reviewColumns+" FROM policy_reviews WHERE id = $1", id)
}

func (s *Store) ListPolicyReviews(ctx context.Context) ([]PolicyReview, error) {
	reviews, err := queryMany[PolicyReview](ctx, s, "SELECT "+reviewColumns+" FROM policy_reviews ORDER BY created_at DESC, id DESC")
	if err == nil && reviews == nil {
		reviews = []PolicyReview{}
	}
	return reviews, err
}

func (s *Store) MarkPolicyReviewPublishing(ctx context.Context, reviewID, deploymentID int64, reviewedBy string) error {
	var reviewer *string
	if reviewedBy != "" {
		reviewer = &reviewedBy
	}
	result, err := s.executor().Exec(ctx, `
		UPDATE policy_reviews
		SET status = 'publishing', deployment_id = $2, reviewed_by = $3
		WHERE id = $1 AND status = 'pending'`, reviewID, deploymentID, reviewer)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return s.reviewTransitionError(ctx, reviewID)
	}
	return nil
}

func (s *Store) FinalizePublishingDeployment(
	ctx context.Context,
	deploymentID, reviewID int64,
	beforeSnapshot, deployedEnv []byte,
	effectiveRev, reviewedBy string,
	publishedAt time.Time,
) error {
	var deployedArg any
	if len(deployedEnv) > 0 {
		deployedArg = deployedEnv
	}
	res, err := s.executor().Exec(ctx, `
		UPDATE policy_deployments
		SET status = 'applied',
		    before_snapshot_json = CASE WHEN $2::jsonb IS NOT NULL THEN $2::jsonb ELSE before_snapshot_json END,
		    deployed_env_json = $3,
		    effective_policy_revision = $4,
		    published_at = $5
		WHERE id = $1 AND status = 'publishing'`, deploymentID, beforeSnapshot, deployedArg, effectiveRev, publishedAt)
	if err != nil {
		return err
	}
	if res.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	var reviewer *string
	if reviewedBy != "" {
		reviewer = &reviewedBy
	}
	revRes, err := s.executor().Exec(ctx, `
		UPDATE policy_reviews
		SET status = 'approved', deployment_id = $2, reviewed_by = $3, decided_at = NOW()
		WHERE id = $1 AND status IN ('publishing', 'pending')`, reviewID, deploymentID, reviewer)
	if err != nil {
		return err
	}
	if revRes.RowsAffected() == 0 {
		return s.reviewTransitionError(ctx, reviewID)
	}
	return nil
}

func (s *Store) AbortPublishingDeployment(ctx context.Context, deploymentID, reviewID int64) error {
	if _, err := s.executor().Exec(ctx, `
		UPDATE policy_deployments
		SET status = 'failed'
		WHERE id = $1 AND status = 'publishing'`, deploymentID); err != nil {
		return err
	}
	if reviewID > 0 {
		if _, err := s.executor().Exec(ctx, `
			UPDATE policy_reviews
			SET status = 'pending', deployment_id = NULL, reviewed_by = NULL
			WHERE id = $1 AND status = 'publishing'`, reviewID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) MarkPolicyReviewApproved(ctx context.Context, reviewID, deploymentID int64, reviewedBy string) error {
	var reviewer *string
	if reviewedBy != "" {
		reviewer = &reviewedBy
	}
	result, err := s.executor().Exec(ctx, `
		UPDATE policy_reviews
		SET status = 'approved', deployment_id = $2, reviewed_by = $3, decided_at = NOW()
		WHERE id = $1 AND status = 'pending'`, reviewID, deploymentID, reviewer)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return s.reviewTransitionError(ctx, reviewID)
	}
	return nil
}

func (s *Store) MarkPolicyReviewSuperseded(ctx context.Context, reviewID, replacementReviewID int64) error {
	result, err := s.executor().Exec(ctx, `
		UPDATE policy_reviews
		SET status = 'superseded', superseded_by_review_id = $2, decided_at = NOW()
		WHERE id = $1 AND status = 'pending'`, reviewID, replacementReviewID)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return s.reviewTransitionError(ctx, reviewID)
	}
	return nil
}

func (s *Store) reviewTransitionError(ctx context.Context, reviewID int64) error {
	var status string
	err := s.executor().QueryRow(ctx, "SELECT status FROM policy_reviews WHERE id = $1", reviewID).Scan(&status)
	if err != nil {
		return err
	}
	return ErrReviewNotPending
}

func (s *Store) DeletePolicyReviews(ctx context.Context) error {
	if _, err := s.executor().Exec(ctx, "UPDATE policy_deployments SET review_id = NULL WHERE review_id IS NOT NULL"); err != nil {
		return err
	}
	if _, err := s.executor().Exec(ctx, "UPDATE policy_reviews SET superseded_by_review_id = NULL WHERE superseded_by_review_id IS NOT NULL"); err != nil {
		return err
	}
	_, err := s.executor().Exec(ctx, "DELETE FROM policy_reviews")
	return err
}

// WithTx executes fn inside a database transaction.
func (s *Store) WithTx(ctx context.Context, fn func(*Store) error) error {
	return pgx.BeginFunc(ctx, s.executor(), func(tx pgx.Tx) error {
		return fn(&Store{pool: s.pool, tx: tx})
	})
}

func (s *Store) ListPolicyDeployments(ctx context.Context) ([]PolicyDeployment, error) {
	return queryMany[PolicyDeployment](ctx, s, "SELECT "+deploymentColumns+" FROM policy_deployments ORDER BY created_at DESC, id DESC")
}

func (s *Store) GetPolicyDeployment(ctx context.Context, id int64) (PolicyDeployment, error) {
	return queryOne[PolicyDeployment](ctx, s, "SELECT "+deploymentColumns+" FROM policy_deployments WHERE id = $1", id)
}

// HasNewerAppliedPolicyOverlap checks exact flag and segment pairs against newer
// applied or in-flight publishing deployments.
func (s *Store) HasNewerAppliedPolicyOverlap(ctx context.Context, id int64) (bool, error) {
	var overlaps bool
	err := s.executor().QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM policy_deployments original
			JOIN policy_deployments newer ON newer.id > original.id AND newer.status IN ('applied', 'publishing')
			CROSS JOIN LATERAL jsonb_array_elements(original.ops_json) AS target(op)
			CROSS JOIN LATERAL jsonb_array_elements(newer.ops_json) AS changed(op)
			WHERE original.id = $1
			  AND target.op->>'feature_name' = changed.op->>'feature_name'
			  AND COALESCE(target.op->>'segment_name', '') = COALESCE(changed.op->>'segment_name', '')
		)`, id).Scan(&overlaps)
	return overlaps, err
}

// HasPublishingPolicyOverlap checks whether an unresolved publishing attempt
// already targets any flag and segment pair in opsJSON.
func (s *Store) HasPublishingPolicyOverlap(ctx context.Context, opsJSON json.RawMessage) (bool, error) {
	var overlaps bool
	err := s.executor().QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM policy_deployments active
			CROSS JOIN LATERAL jsonb_array_elements(active.ops_json) AS existing(op)
			CROSS JOIN LATERAL jsonb_array_elements($1::jsonb) AS candidate(op)
			WHERE active.status = 'publishing'
			  AND existing.op->>'feature_name' = candidate.op->>'feature_name'
			  AND COALESCE(existing.op->>'segment_name', '') = COALESCE(candidate.op->>'segment_name', '')
		)`, opsJSON).Scan(&overlaps)
	return overlaps, err
}

func (s *Store) MarkDeploymentRolledBack(ctx context.Context, id int64) error {
	result, err := s.executor().Exec(ctx, `
		UPDATE policy_deployments
		SET status = 'rolled_back', rolled_back_at = COALESCE(rolled_back_at, NOW())
		WHERE id = $1`, id)
	if err == nil && result.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}

func queryOne[T any](ctx context.Context, s *Store, sql string, args ...any) (T, error) {
	rows, err := s.executor().Query(ctx, sql, args...)
	if err != nil {
		var zero T
		return zero, err
	}
	return pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[T])
}

func queryMany[T any](ctx context.Context, s *Store, sql string, args ...any) ([]T, error) {
	rows, err := s.executor().Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[T])
}

func (s *Store) DeleteSeededRuns(ctx context.Context) error {
	_, err := s.executor().Exec(ctx, "DELETE FROM agent_runs WHERE source = 'seeded'")
	return err
}

// RecordRunToolCall serializes gateway calls within a run so the budget check
// and step allocation see every previously recorded call.
func (s *Store) RecordRunToolCall(ctx context.Context, run AgentRun, call *ToolCall, execute func(recorded int) error) error {
	run.setDefaults()
	if run.Source == "" {
		run.Source = "live"
	}
	return pgx.BeginFunc(ctx, s.executor(), func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_runs (run_id, source, agent_id, env, record_id, tier, task_id, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, 'running') ON CONFLICT (run_id) DO NOTHING`,
			run.RunID, run.Source, run.AgentID, run.Env, run.RecordID, run.Tier, run.TaskID)
		if err != nil {
			return err
		}
		var source string
		err = tx.QueryRow(ctx, "SELECT source FROM agent_runs WHERE run_id = $1 FOR UPDATE", run.RunID).Scan(&source)
		if err != nil {
			return err
		}
		if source != run.Source {
			return errors.New("run ID already belongs to a different source")
		}
		var count int
		err = tx.QueryRow(ctx, `
			SELECT COUNT(*), COALESCE(MAX(step_index), 0) + 1 FROM tool_calls WHERE run_id = $1`,
			run.RunID).Scan(&count, &call.StepIndex)
		if err != nil {
			return err
		}
		if err := execute(count); err != nil {
			return err
		}
		call.RunID = run.RunID
		store := &Store{pool: s.pool, tx: tx}
		call.ID, err = store.InsertToolCall(ctx, *call)
		return err
	})
}
