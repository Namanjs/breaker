import type {
  EnvironmentSummary,
  ExperimentOverview,
  ExperimentRunStatus,
  ExperimentVariantName,
  PolicyDeployment,
  RunWithCalls,
  VariantMetrics,
} from './api'
import { ActionFeedback, type Feedback } from './InspectMode'
import { Badge, money, parseFlagConfig } from './ui'

const variantTitles = { control: 'Control', strict: 'Strict', balanced: 'Balanced' }

function VariantCard({ variant, total, recommended, disabled, onPromote }: {
  variant: VariantMetrics
  total: number
  recommended: boolean
  disabled: boolean
  onPromote: (name: ExperimentVariantName) => void
}) {
  const { policy, variant_name: name } = variant
  const title = variantTitles[name]

  return (
    <article className="experiment-card" data-recommended={recommended}>
      <header className="experiment-row">
        <h2>{title}</h2>
        {recommended && <Badge tone="indigo">Recommended</Badge>}
        <Badge className="mono">
          {policy.max_amount === undefined ? 'No transfer cap' : `max ${money(policy.max_amount)}`}
          {!!policy.max_actions_per_run && ` · ${policy.max_actions_per_run} actions/run`}
        </Badge>
      </header>

      <div className="experiment-split">
        <p className="mono">
          Configured {variant.configured_split_pct}% · Actual {variant.actual_split_pct.toFixed(1)}% ({variant.runs}/{total})
        </p>
        <div className="experiment-split-track" aria-hidden="true">
          <span style={{ width: `${variant.configured_split_pct}%` }} />
        </div>
        <div className="experiment-split-track actual" aria-hidden="true">
          <span style={{ width: `${variant.actual_split_pct}%` }} />
        </div>
      </div>

      <dl className="experiment-metrics">
        <div className="experiment-key-metric">
          <dt>Tasks Completed</dt>
          <dd className="mono">
            <strong>{variant.task_completion_rate.toFixed(1)}%</strong>
            <span>{variant.completed_tasks}/{variant.runs} tasks</span>
          </dd>
        </div>
        <div className="experiment-key-metric">
          <dt>$ Blocked</dt>
          <dd className="mono">
            <strong className="emerald">{money(variant.dollars_blocked)}</strong>
            <span>{money(variant.dollars_allowed)} allowed</span>
          </dd>
        </div>
        <div>
          <dt>Call Rates <span className="muted">· escalations per run</span></dt>
          <dd className="mono">
            <span>Allowed {variant.allowed_rate}%</span>
            <span className="rose">Blocked {variant.blocked_rate}%</span>
            <span className="amber">Escalated {variant.escalated_rate}%</span>
          </dd>
        </div>
        <div>
          <dt>Safety &amp; Friction</dt>
          <dd className="mono">
            <span title="Allowed VIP transfers">VIP protected: {variant.vip_protected}</span>
            <span title="Blocked VIP or safe tool calls">False positives: {variant.false_positives}</span>
            <span title="Blocked standard transfers of $100 or less">Routine blocked: {variant.routine_blocked}</span>
          </dd>
        </div>
      </dl>

      <button
        type="button"
        className={`btn ${recommended ? 'btn-primary' : 'btn-subtle'}`}
        disabled={disabled}
        aria-label={`Promote Winner: ${title}`}
        onClick={() => onPromote(name)}
      >
        Promote Winner
      </button>
    </article>
  )
}

export function ExperimentsMode({
  overview, status, error, runs, deployments, environment, busy, starting, feedback,
  onRun, onPromote, onRevert,
}: {
  overview?: ExperimentOverview
  status?: ExperimentRunStatus
  error: string
  runs?: RunWithCalls[]
  deployments?: PolicyDeployment[]
  environment?: EnvironmentSummary
  busy: boolean
  starting: boolean
  feedback: Feedback | null
  onRun: () => void
  onPromote: (name: ExperimentVariantName) => void
  onRevert: (id: number) => void
}) {
  const promotion = deployments?.find(deployment =>
    deployment.status === 'applied' && deployment.summary.startsWith('Promote experiment variant '),
  )
  const promotionSynced = promotion && overview?.enabled === false && environment && promotion.ops_json.every(op => {
    const live = op.segment_name
      ? environment.overrides.find(override => override.feature_name === op.feature_name && override.segment_name === op.segment_name)
      : environment.flags[op.feature_name]
    if (!live || live.enabled !== op.enabled) return false
    if ('priority' in live && live.priority !== op.priority) return false
    if (!op.remote_config) return true
    const config = parseFlagConfig(live)
    return config && Object.entries(op.remote_config).every(([key, value]) => config[key] === value)
  })
  const running = status?.state === 'running'
  const disabled = busy || running || !overview?.enabled
  const winner = overview?.recommended_winner
  const total = overview?.variants.reduce((sum, variant) => sum + variant.runs, 0) ?? 0
  const callCount = runs?.reduce((sum, run) => sum + run.calls.length, 0)

  return (
    <main className="experiments-workspace" aria-labelledby="experiments-title">
      <section className="experiment-controls">
        <div className="experiment-row">
          <h1 id="experiments-title">Policy Experiments</h1>
          <Badge tone="teal"><code>{overview?.flag_name ?? 'experiment_transfer_policy'}</code></Badge>
          {overview && (
            <Badge className="mono" tone={overview.enabled ? 'green' : 'neutral'}>
              {overview.enabled
                ? `ACTIVE · ${overview.variants.map(variant => variant.configured_split_pct).join(' / ')}`
                : promotion ? 'OFF · PROMOTED' : 'OFF'}
            </Badge>
          )}
        </div>
        <div className="experiment-row">
          <Badge className="experiment-traffic-label" tone="sky">
            {overview?.traffic_label ?? 'Synthetic identities via live /mcp + Flagsmith Edge'} · {status?.total ?? 42} runs (36 standard + 6 VIP), 0 LLM calls
          </Badge>
          <button type="button" className="btn btn-primary" disabled={disabled} onClick={onRun}>
            {running ? `Running ${status.completed} / ${status.total}…` : starting ? 'Starting…' : 'Run Synthetic Experiment Traffic'}
          </button>
        </div>
      </section>

      {promotion && (
        <div className="experiment-strip experiment-promotion">
          <span>
            <strong>{promotionSynced ? 'Promoted to Flagsmith · Synced' : 'Promoted to Flagsmith'}</strong>
            <span className="muted"> · {promotion.summary.replace('Promote experiment variant ', '')}</span>
          </span>
          <button
            type="button"
            className="btn btn-revert btn-sm"
            disabled={busy || running}
            onClick={() => onRevert(promotion.id)}
          >
            Revert
          </button>
        </div>
      )}

      <ActionFeedback feedback={feedback} />
      {error && <p className="experiment-strip error" role="alert">{error}</p>}
      {status?.state === 'error' && <p className="experiment-strip error" role="alert">{status.error ?? 'Experiment traffic failed.'}</p>}
      {status?.state === 'stopped' && <p className="experiment-strip" role="status">Experiment traffic stopped.</p>}
      {status?.state === 'completed' && <p className="experiment-run-complete mono" role="status">{status.completed} / {status.total} synthetic runs completed</p>}
      {!overview && !error && <p className="muted" role="status">Loading policy experiments…</p>}

      {overview && (
        <>
          <div className="experiment-strip">
            {winner && <Badge tone="indigo">Recommended · {variantTitles[winner]}</Badge>}
            <span>{overview.recommendation_reason}</span>
          </div>

          <section className="experiment-variants" aria-label="Variant metrics">
            {overview.variants.map(variant => (
              <VariantCard
                key={variant.variant_name}
                variant={variant}
                total={total}
                recommended={variant.variant_name === winner}
                disabled={disabled}
                onPromote={onPromote}
              />
            ))}
          </section>

          <section className="experiment-offline" aria-labelledby="experiment-offline-title">
            <header className="experiment-row">
              <h2 id="experiment-offline-title">Offline Multi-Variant Dry Run</h2>
              <Badge tone="teal">Flagsmith Go SDK v5 · Offline Mode</Badge>
              {runs && <span className="muted">{runs.length} historical runs · {callCount} calls</span>}
            </header>
            <div className="experiment-table-scroll" tabIndex={0} role="region" aria-label="Offline variant comparison">
              <table className="experiment-table" aria-labelledby="experiment-offline-title">
                <thead>
                  <tr>
                    <th scope="col">Variant</th>
                    <th scope="col">Split</th>
                    <th scope="col">Exposure Prevented</th>
                    <th scope="col">Blocked</th>
                    <th scope="col">Cancelled Follow-ups</th>
                    <th scope="col">Preserved</th>
                    <th scope="col">VIP Regressions</th>
                    <th scope="col">Safety Guard</th>
                  </tr>
                </thead>
                <tbody className="mono">
                  {overview.offline_comparison.variants.map(row => (
                    <tr key={row.variant_name}>
                      <th scope="row">{variantTitles[row.variant_name]}</th>
                      <td>{row.percentage_allocation}%</td>
                      <td className="emerald">{money(row.dollar_exposure_prevented)}</td>
                      <td>{row.blocked_count}</td>
                      <td>{row.cancelled_followups_count}</td>
                      <td>{row.preserved_count}</td>
                      <td>{row.vip_regressions}</td>
                      <td><Badge tone={row.passes_safety_guard ? 'green' : 'red'}>{row.passes_safety_guard ? 'Pass' : 'Fail'}</Badge></td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </section>
        </>
      )}
    </main>
  )
}
