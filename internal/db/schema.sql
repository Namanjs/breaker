CREATE TABLE IF NOT EXISTS ops_records (
    record_id TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('account','service')),
    owner_name TEXT NOT NULL,
    tier TEXT NOT NULL CHECK (tier IN ('vip','standard')),
    env TEXT NOT NULL CHECK (env IN ('prod','staging')),
    title TEXT NOT NULL,
    amount DOUBLE PRECISION NOT NULL DEFAULT 0,
    transferred_amount DOUBLE PRECISION NOT NULL DEFAULT 0,
    status TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS agent_runs (
    run_id TEXT PRIMARY KEY,
    source TEXT NOT NULL,
    agent_id TEXT NOT NULL DEFAULT 'finance-bot',
    env TEXT NOT NULL DEFAULT 'prod',
    record_id TEXT NOT NULL DEFAULT '',
    tier TEXT NOT NULL DEFAULT 'standard',
    task_id TEXT NOT NULL DEFAULT '',
    request_message TEXT NOT NULL DEFAULT '',
    final_reply TEXT,
    status TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Preserve existing run history and its linked tool calls when upgrading v1.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_attribute
        WHERE attrelid = 'agent_runs'::regclass AND attname = 'ticket_id' AND NOT attisdropped
    ) THEN
        ALTER TABLE agent_runs RENAME COLUMN ticket_id TO task_id;
        ALTER TABLE agent_runs RENAME COLUMN order_id TO record_id;
        ALTER TABLE agent_runs RENAME COLUMN customer_tier TO tier;
        ALTER TABLE agent_runs RENAME COLUMN customer_message TO request_message;
        ALTER TABLE agent_runs
            ALTER COLUMN task_id SET DEFAULT '',
            ALTER COLUMN record_id SET DEFAULT '',
            ALTER COLUMN tier SET DEFAULT 'standard',
            ALTER COLUMN request_message SET DEFAULT '';
    END IF;
END $$;

ALTER TABLE agent_runs
    ADD COLUMN IF NOT EXISTS agent_id TEXT NOT NULL DEFAULT 'finance-bot',
    ADD COLUMN IF NOT EXISTS env TEXT NOT NULL DEFAULT 'prod';

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'agent_runs'::regclass AND conname = 'agent_runs_source_valid'
    ) THEN
        ALTER TABLE agent_runs DROP CONSTRAINT IF EXISTS agent_runs_source_check;
        ALTER TABLE agent_runs ADD CONSTRAINT agent_runs_source_valid
            CHECK (source IN ('seeded','live','experiment'));
    END IF;
END $$;

CREATE TABLE IF NOT EXISTS tool_calls (
    id BIGSERIAL PRIMARY KEY,
    run_id TEXT NOT NULL REFERENCES agent_runs(run_id) ON DELETE CASCADE,
    step_index INT NOT NULL,
    tool_name TEXT NOT NULL,
    arguments_json JSONB NOT NULL,
    resolved_traits_json JSONB NOT NULL,
    decision TEXT NOT NULL,
    block_reason TEXT,
    matched_flag TEXT,
    matched_segment TEXT,
    policy_snapshot_json JSONB,
    response_json JSONB NOT NULL,
    dependency_kind TEXT NOT NULL DEFAULT 'unknown' CHECK (dependency_kind IN ('dependent', 'independent', 'unknown')),
    depends_on_step INTEGER NULL,
    policy_revision TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE tool_calls ADD COLUMN IF NOT EXISTS dependency_kind TEXT NOT NULL DEFAULT 'unknown' CHECK (dependency_kind IN ('dependent', 'independent', 'unknown'));
ALTER TABLE tool_calls ADD COLUMN IF NOT EXISTS depends_on_step INTEGER NULL;
ALTER TABLE tool_calls ADD COLUMN IF NOT EXISTS policy_revision TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_tool_calls_run_step ON tool_calls(run_id, step_index);
CREATE INDEX IF NOT EXISTS idx_tool_calls_policy_revision_time ON tool_calls(policy_revision, created_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS policy_deployments (
    id BIGSERIAL PRIMARY KEY,
    prompt TEXT NOT NULL,
    summary TEXT NOT NULL,
    rationale TEXT NOT NULL,
    ops_json JSONB NOT NULL,
    before_snapshot_json JSONB NOT NULL,
    what_if_summary_json JSONB NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('publishing','applied','rolled_back','failed')),
    approval_mode TEXT NOT NULL DEFAULT 'human_approved' CHECK (approval_mode IN ('human_approved','autonomous_guard')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    rolled_back_at TIMESTAMPTZ
);

DO $$
BEGIN
    ALTER TABLE policy_deployments DROP CONSTRAINT IF EXISTS policy_deployments_status_check;
    ALTER TABLE policy_deployments ADD CONSTRAINT policy_deployments_status_check
        CHECK (status IN ('publishing','applied','rolled_back','failed'));
END $$;

ALTER TABLE policy_deployments
    ADD COLUMN IF NOT EXISTS approval_mode TEXT NOT NULL DEFAULT 'human_approved' CHECK (approval_mode IN ('human_approved','autonomous_guard'));

CREATE TABLE IF NOT EXISTS policy_reviews (
    id BIGSERIAL PRIMARY KEY,
    prompt TEXT NOT NULL,
    summary TEXT NOT NULL,
    rationale TEXT NOT NULL,
    ops_json JSONB NOT NULL,
    baseline_env_revision TEXT NOT NULL,
    trace_fingerprint TEXT NOT NULL,
    reviewed_call_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
    report_json JSONB NOT NULL,
    report_hash TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'publishing', 'approved', 'superseded', 'rejected')),
    proposed_by TEXT NOT NULL DEFAULT '',
    author_authenticated BOOLEAN NOT NULL DEFAULT FALSE,
    reviewed_by TEXT,
    superseded_by_review_id BIGINT NULL REFERENCES policy_reviews(id),
    deployment_id BIGINT NULL REFERENCES policy_deployments(id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    decided_at TIMESTAMPTZ NULL
);

DO $$
BEGIN
    ALTER TABLE policy_reviews DROP CONSTRAINT IF EXISTS policy_reviews_status_check;
    ALTER TABLE policy_reviews ADD CONSTRAINT policy_reviews_status_check
        CHECK (status IN ('pending', 'publishing', 'approved', 'superseded', 'rejected'));
END $$;

ALTER TABLE policy_reviews
    ADD COLUMN IF NOT EXISTS reviewed_call_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS proposed_by TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS author_authenticated BOOLEAN NOT NULL DEFAULT FALSE;

CREATE INDEX IF NOT EXISTS idx_policy_reviews_created ON policy_reviews(created_at DESC, id DESC);

ALTER TABLE policy_deployments
    ADD COLUMN IF NOT EXISTS review_id BIGINT NULL REFERENCES policy_reviews(id),
    ADD COLUMN IF NOT EXISTS proposed_by TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS approved_by TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS effective_policy_revision TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS deployed_env_json JSONB NULL,
    ADD COLUMN IF NOT EXISTS baseline_env_json JSONB NULL,
    ADD COLUMN IF NOT EXISTS expected_env_json JSONB NULL,
    ADD COLUMN IF NOT EXISTS published_at TIMESTAMPTZ NULL;
