CREATE TABLE IF NOT EXISTS orders (
    order_id TEXT PRIMARY KEY,
    customer_name TEXT NOT NULL,
    customer_tier TEXT NOT NULL CHECK (customer_tier IN ('vip','standard')),
    item_name TEXT NOT NULL,
    amount DOUBLE PRECISION NOT NULL,
    status TEXT NOT NULL,
    refunded_amount DOUBLE PRECISION NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS agent_runs (
    run_id TEXT PRIMARY KEY,
    source TEXT NOT NULL CHECK (source IN ('seeded','live')),
    ticket_id TEXT NOT NULL,
    order_id TEXT NOT NULL,
    customer_tier TEXT NOT NULL,
    customer_message TEXT NOT NULL,
    final_reply TEXT,
    status TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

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
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_tool_calls_run_step ON tool_calls(run_id, step_index);

CREATE TABLE IF NOT EXISTS policy_deployments (
    id BIGSERIAL PRIMARY KEY,
    prompt TEXT NOT NULL,
    summary TEXT NOT NULL,
    rationale TEXT NOT NULL,
    ops_json JSONB NOT NULL,
    before_snapshot_json JSONB NOT NULL,
    what_if_summary_json JSONB NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('applied','rolled_back')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    rolled_back_at TIMESTAMPTZ
);
