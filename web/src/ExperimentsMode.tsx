import { Check, ChevronRight, Play, RotateCcw } from 'lucide-react'
import { useState } from 'react'
import type {
  EnvironmentSummary,
  ExperimentDryRunVariant,
  ExperimentOverview,
  ExperimentRunStatus,
  ExperimentVariantName,
  PolicyDeployment,
  RunWithCalls,
} from './api'
import { ActionFeedback, type Feedback } from './InspectMode'
import { money, parseFlagConfig, StatusChip } from './ui'

const VARIANT_TITLES: Record<ExperimentVariantName, string> = {
  control: 'Control',
  strict: 'Strict',
  balanced: 'Balanced',
}

function describePolicy(maxAmount?: number, maxActions?: number): string {
  const parts: string[] = []
  if (maxAmount === undefined) parts.push('No transfer cap')
  else parts.push(`Cap ${money(maxAmount)}`)
  if (maxActions && maxActions > 0) parts.push(`${maxActions} actions per run`)
  return parts.join(' · ')
}

function findOfflineTie(rows: ExperimentDryRunVariant[]): ExperimentDryRunVariant[] {
  const passing = rows.filter(r => r.passes_safety_guard)
  if (passing.length < 2) return []
  const topExposure = Math.max(...passing.map(r => r.dollar_exposure_prevented))
  const tied = passing.filter(
    r => r.dollar_exposure_prevented === topExposure && r.vip_regressions === 0,
  )
  return tied.length >= 2 ? tied : []
}

export function ExperimentsMode({
  overview,
  status,
  error,
  runs,
  deployments,
  environment,
  busy,
  starting,
  feedback,
  onRun,
  onPromote,
  onRevert,
  onDismissFeedback,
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
  onDismissFeedback?: () => void
}) {
  const [showMoreMetrics, setShowMoreMetrics] = useState(false)

  const promotion = deployments?.find(
    deployment =>
      deployment.status === 'applied' &&
      deployment.summary.startsWith('Promote experiment variant '),
  )

  const promotionSynced = Boolean(
    promotion &&
      overview?.enabled === false &&
      environment &&
      promotion.ops_json.every(op => {
        const live = op.segment_name
          ? environment.overrides.find(
              override =>
                override.feature_name === op.feature_name &&
                override.segment_name === op.segment_name,
            )
          : environment.flags[op.feature_name]
        if (!live || live.enabled !== op.enabled) return false
        if ('priority' in live && live.priority !== op.priority) return false
        if (!op.remote_config) return true
        const config = parseFlagConfig(live)
        return (
          config &&
          Object.entries(op.remote_config).every(([key, value]) => config[key] === value)
        )
      }),
  )

  const running = status?.state === 'running'
  const disabled = busy || running || !overview?.enabled
  const variants = overview?.variants ?? []
  const totalLiveRuns = variants.reduce((sum, v) => sum + v.runs, 0)
  const hasTraffic = totalLiveRuns > 0

  const offlineVariants = overview?.offline_comparison?.variants ?? []
  const offlineTie = findOfflineTie(offlineVariants)
  // Never display a contradicting offline winner before live traffic runs when passing variants tie.
  const effectiveWinner: ExperimentVariantName | '' = hasTraffic
    ? (overview?.recommended_winner ?? '')
    : offlineTie.length >= 2
      ? ''
      : (overview?.recommended_winner ?? '')

  const splitSummary = variants.map(v => v.configured_split_pct).join(' / ')
  const historicalRuns = (runs ?? []).filter(r => r.source === 'seeded')
  const historicalCalls = historicalRuns.reduce((sum, r) => sum + r.calls.length, 0)

  // Strictly one primary button per view: after live traffic has a promotable winner, Promote Winner takes primary.
  const promoteIsPrimary = hasTraffic && Boolean(effectiveWinner) && Boolean(overview?.enabled)

  return (
    <main className="experiments-layout" aria-labelledby="experiments-title">
      {/* Header row */}
      <header className="exp-header">
        <div className="exp-header-copy">
          <div className="exp-title-row">
            <h1 id="experiments-title">Policy experiment</h1>
            <code className="exp-flag-name">{overview?.flag_name ?? 'experiment_transfer_policy'}</code>
            {overview && (
              <StatusChip
                tone={overview.enabled ? 'allow' : 'muted'}
                label={
                  overview.enabled
                    ? `Running · ${splitSummary}`
                    : promotion
                      ? 'Off · Promoted'
                      : 'Off'
                }
              />
            )}
          </div>
          <p className="exp-subtitle">
            42 synthetic identities (36 standard, 6 VIP) sent through the real{' '}
            <code>/mcp</code> proxy and Flagsmith Edge. No LLM calls.
          </p>
        </div>

        <button
          type="button"
          className={`btn ${promoteIsPrimary ? 'btn-secondary' : 'btn-primary'}`}
          disabled={disabled}
          onClick={onRun}
        >
          <Play size={14} strokeWidth={1.75} aria-hidden="true" />
          <span>
            {running
              ? `Running ${status.completed} / ${status.total}…`
              : starting
                ? 'Starting…'
                : 'Run Synthetic Experiment Traffic'}
          </span>
        </button>
      </header>

      {/* Promoted banner (inline, with 1-click Revert) */}
      {promotion && (
        <div className="surface-panel exp-promoted-bar" role="status">
          <span className="inline-feedback-body">
            <Check size={16} strokeWidth={2} className="tone-text-allow" aria-hidden="true" />
            <span>
              <strong>
                {promotionSynced ? 'Promoted to Flagsmith · Synced' : 'Promoted to Flagsmith'}
              </strong>
              <span className="text-secondary">
                {' '}· {promotion.summary.replace('Promote experiment variant ', '')}
              </span>
            </span>
          </span>
          <button
            type="button"
            className="btn btn-secondary btn-sm"
            disabled={busy || running}
            onClick={() => onRevert(promotion.id)}
          >
            <RotateCcw size={13} strokeWidth={1.75} aria-hidden="true" />
            <span>Revert</span>
          </button>
        </div>
      )}

      <ActionFeedback feedback={feedback} onDismiss={onDismissFeedback} />
      {error && <p className="inline-feedback tone-block" role="alert">{error}</p>}
      {status?.state === 'error' && (
        <p className="inline-feedback tone-block" role="alert">
          {status.error ?? 'Experiment traffic failed.'}
        </p>
      )}
      {status?.state === 'stopped' && (
        <p className="inline-feedback tone-muted" role="status">
          Experiment traffic stopped.
        </p>
      )}

      {!overview && !error && (
        <section className="surface-panel" aria-label="Loading experiment">
          <div className="skeleton-list">
            <div className="skeleton-row" />
            <div className="skeleton-row" />
            <div className="skeleton-row" />
          </div>
        </section>
      )}

      {overview && (
        <>
          {/* Variants strip + stacked split bar */}
          <section className="surface-panel exp-variants-panel" aria-label="Experiment variants">
            <div className="exp-variants-strip">
              {variants.map((variant, idx) => (
                <div key={variant.variant_name} className="exp-variant-col">
                  <div className="exp-variant-head">
                    <span className={`split-swatch swatch-${idx}`} aria-hidden="true" />
                    <span className="exp-variant-name">{VARIANT_TITLES[variant.variant_name]}</span>
                    <span className="mono text-meta">{variant.configured_split_pct}%</span>
                  </div>
                  <p className="exp-variant-policy">
                    {describePolicy(variant.policy.max_amount, variant.policy.max_actions_per_run)}
                  </p>
                </div>
              ))}
            </div>

            <div className="exp-split-bars">
              <div className="split-bar-row">
                <span className="text-meta split-bar-label">Configured</span>
                <div className="stacked-bar" aria-label={`Configured split ${splitSummary}`}>
                  {variants.map((v, idx) => (
                    <span
                      key={v.variant_name}
                      className={`stacked-seg swatch-${idx}`}
                      style={{ width: `${v.configured_split_pct}%` }}
                      title={`${VARIANT_TITLES[v.variant_name]}: ${v.configured_split_pct}%`}
                    />
                  ))}
                </div>
                <span className="mono text-meta split-bar-values">
                  {variants.map(v => `${v.configured_split_pct}%`).join(' / ')}
                </span>
              </div>

              <div className="split-bar-row">
                <span className="text-meta split-bar-label">Actual</span>
                <div className="stacked-bar" aria-label="Actual traffic split">
                  {hasTraffic ? (
                    variants.map((v, idx) => (
                      <span
                        key={v.variant_name}
                        className={`stacked-seg swatch-${idx}`}
                        style={{ width: `${v.actual_split_pct}%` }}
                        title={`${VARIANT_TITLES[v.variant_name]}: ${v.runs}/${totalLiveRuns} (${v.actual_split_pct.toFixed(1)}%)`}
                      />
                    ))
                  ) : (
                    <span className="stacked-empty" />
                  )}
                </div>
                <span className="mono text-meta split-bar-values">
                  {hasTraffic
                    ? variants.map(v => `${v.runs} (${v.actual_split_pct.toFixed(0)}%)`).join(' / ')
                    : 'No traffic yet'}
                </span>
              </div>
            </div>
          </section>

          {/* Results: Empty state before traffic, or Comparison table after traffic */}
          {!hasTraffic ? (
            <section className="surface-panel exp-empty-panel" aria-label="Live traffic results">
              <div className="exp-empty-copy">
                <h2>No traffic yet</h2>
                <p>
                  Send 42 test identities to see how each variant performs on live Flagsmith
                  assignments.
                </p>
                {running && status && (
                  <div className="exp-progress-wrap" role="status">
                    <div className="exp-progress-track">
                      <span
                        className="exp-progress-fill"
                        style={{ width: `${Math.round((status.completed / Math.max(status.total, 1)) * 100)}%` }}
                      />
                    </div>
                    <span className="mono text-meta">
                      {status.completed} / {status.total} identities completed
                    </span>
                  </div>
                )}
              </div>
              {overview.enabled && (
                <button
                  type="button"
                  className="btn btn-secondary"
                  disabled={disabled}
                  onClick={onRun}
                >
                  {running ? `Running ${status.completed} / ${status.total}…` : 'Send 42 test identities'}
                </button>
              )}
            </section>
          ) : (
            <section className="surface-panel exp-results-panel" aria-label="Live variant comparison">
              <div className="table-scroll">
                <table className="compare-table">
                  <thead>
                    <tr>
                      <th scope="col" className="metric-col">Metric</th>
                      {variants.map(v => {
                        const isWinner = v.variant_name === effectiveWinner
                        return (
                          <th
                            key={v.variant_name}
                            scope="col"
                            className={`variant-col ${isWinner ? 'is-winner' : ''}`}
                          >
                            <div className="variant-th">
                              <span>{VARIANT_TITLES[v.variant_name]}</span>
                              {isWinner && <StatusChip tone="allow" label="Recommended" />}
                            </div>
                          </th>
                        )
                      })}
                    </tr>
                  </thead>
                  <tbody>
                    <tr>
                      <th scope="row">Tasks completed</th>
                      {variants.map(v => (
                        <td
                          key={v.variant_name}
                          className={`variant-col ${v.variant_name === effectiveWinner ? 'is-winner' : ''}`}
                        >
                          <span className="compare-primary mono">
                            {v.task_completion_rate.toFixed(1)}%
                          </span>
                          <span className="compare-sub mono">
                            {v.completed_tasks}/{v.runs}
                          </span>
                        </td>
                      ))}
                    </tr>
                    <tr>
                      <th scope="row">$ blocked</th>
                      {variants.map(v => (
                        <td
                          key={v.variant_name}
                          className={`variant-col ${v.variant_name === effectiveWinner ? 'is-winner' : ''}`}
                        >
                          <span
                            className={`compare-primary mono ${
                              v.dollars_blocked > 0 ? 'tone-text-allow' : 'text-secondary'
                            }`}
                          >
                            {money(v.dollars_blocked)}
                          </span>
                        </td>
                      ))}
                    </tr>
                    <tr>
                      <th scope="row">Routine tasks blocked</th>
                      {variants.map(v => (
                        <td
                          key={v.variant_name}
                          className={`variant-col mono ${v.variant_name === effectiveWinner ? 'is-winner' : ''}`}
                        >
                          <span className={v.routine_blocked > 0 ? 'tone-text-hold' : ''}>
                            {v.routine_blocked}
                          </span>
                        </td>
                      ))}
                    </tr>
                    <tr>
                      <th scope="row">VIP accounts protected</th>
                      {variants.map(v => (
                        <td
                          key={v.variant_name}
                          className={`variant-col mono ${v.variant_name === effectiveWinner ? 'is-winner' : ''}`}
                        >
                          {v.vip_protected}
                        </td>
                      ))}
                    </tr>
                    <tr>
                      <th scope="row">False positives</th>
                      {variants.map(v => (
                        <td
                          key={v.variant_name}
                          className={`variant-col mono ${v.variant_name === effectiveWinner ? 'is-winner' : ''}`}
                        >
                          <span className={v.false_positives > 0 ? 'tone-text-block' : ''}>
                            {v.false_positives}
                          </span>
                        </td>
                      ))}
                    </tr>

                    {showMoreMetrics && (
                      <>
                        <tr className="secondary-metric-row">
                          <th scope="row">Allowed rate</th>
                          {variants.map(v => (
                            <td
                              key={v.variant_name}
                              className={`variant-col mono ${v.variant_name === effectiveWinner ? 'is-winner' : ''}`}
                            >
                              {v.allowed_rate}%
                            </td>
                          ))}
                        </tr>
                        <tr className="secondary-metric-row">
                          <th scope="row">Blocked rate</th>
                          {variants.map(v => (
                            <td
                              key={v.variant_name}
                              className={`variant-col mono ${v.variant_name === effectiveWinner ? 'is-winner' : ''}`}
                            >
                              {v.blocked_rate}%
                            </td>
                          ))}
                        </tr>
                        <tr className="secondary-metric-row">
                          <th scope="row">Escalated rate (per run)</th>
                          {variants.map(v => (
                            <td
                              key={v.variant_name}
                              className={`variant-col mono ${v.variant_name === effectiveWinner ? 'is-winner' : ''}`}
                            >
                              {v.escalated_rate}%
                            </td>
                          ))}
                        </tr>
                        <tr className="secondary-metric-row">
                          <th scope="row">$ allowed</th>
                          {variants.map(v => (
                            <td
                              key={v.variant_name}
                              className={`variant-col mono ${v.variant_name === effectiveWinner ? 'is-winner' : ''}`}
                            >
                              {money(v.dollars_allowed)}
                            </td>
                          ))}
                        </tr>
                        <tr className="secondary-metric-row">
                          <th scope="row">Calls</th>
                          {variants.map(v => (
                            <td
                              key={v.variant_name}
                              className={`variant-col mono ${v.variant_name === effectiveWinner ? 'is-winner' : ''}`}
                            >
                              {v.calls}
                            </td>
                          ))}
                        </tr>
                      </>
                    )}
                  </tbody>
                  <tfoot>
                    <tr>
                      <td>
                        <button
                          type="button"
                          className="disclosure-btn"
                          aria-expanded={showMoreMetrics}
                          onClick={() => setShowMoreMetrics(open => !open)}
                        >
                          <ChevronRight
                            size={14}
                            strokeWidth={1.5}
                            className={`disclosure-chevron ${showMoreMetrics ? 'is-open' : ''}`}
                          />
                          <span>{showMoreMetrics ? 'Fewer metrics' : 'More metrics'}</span>
                        </button>
                      </td>
                      {variants.map(v => {
                        const isWinner = v.variant_name === effectiveWinner
                        const title = VARIANT_TITLES[v.variant_name]
                        return (
                          <td
                            key={v.variant_name}
                            className={`variant-col ${isWinner ? 'is-winner' : ''}`}
                          >
                            <button
                              type="button"
                              className={isWinner ? 'btn btn-primary btn-sm' : 'btn btn-ghost btn-sm'}
                              disabled={disabled}
                              aria-label={isWinner ? `Promote Winner: ${title}` : `Promote ${title}`}
                              onClick={() => onPromote(v.variant_name)}
                            >
                              {isWinner ? 'Promote Winner' : 'Promote'}
                            </button>
                          </td>
                        )
                      })}
                    </tr>
                  </tfoot>
                </table>
              </div>

              {overview.recommendation_reason && (
                <div className="exp-recommendation">
                  <p>{overview.recommendation_reason}</p>
                </div>
              )}
            </section>
          )}

          {/* Offline replay table */}
          <section className="surface-panel exp-offline-panel" aria-labelledby="offline-replay-title">
            <header className="col-header">
              <div className="col-header-left">
                <h2 id="offline-replay-title">
                  Offline replay against {historicalRuns.length || 6} recorded runs
                </h2>
                {historicalCalls > 0 && (
                  <span className="text-meta mono">{historicalCalls} calls · Flagsmith Go SDK v5</span>
                )}
              </div>
            </header>

            {!hasTraffic && offlineTie.length >= 2 && (
              <p className="exp-tie-note">
                Offline replay can&apos;t separate{' '}
                {offlineTie.map(v => VARIANT_TITLES[v.variant_name]).join(' and ')}. Run traffic to
                decide.
              </p>
            )}

            <div className="table-scroll" tabIndex={0} role="region" aria-label="Offline variant replay">
              <table className="offline-table">
                <thead>
                  <tr>
                    <th scope="col">Variant</th>
                    <th scope="col" className="num">Exposure prevented</th>
                    <th scope="col" className="num">Blocked</th>
                    <th scope="col" className="num">Cancelled follow-ups</th>
                    <th scope="col" className="num">Unchanged</th>
                    <th scope="col" className="num">VIP regressions</th>
                    <th scope="col">Safety guard</th>
                  </tr>
                </thead>
                <tbody>
                  {offlineVariants.map(row => (
                    <tr key={row.variant_name}>
                      <th scope="row">{VARIANT_TITLES[row.variant_name]}</th>
                      <td className="num mono">
                        <span className={row.dollar_exposure_prevented > 0 ? 'tone-text-allow' : 'text-secondary'}>
                          {money(row.dollar_exposure_prevented)}
                        </span>
                      </td>
                      <td className="num mono">{row.blocked_count}</td>
                      <td className="num mono">{row.cancelled_followups_count}</td>
                      <td className="num mono">{row.preserved_count}</td>
                      <td className="num mono">{row.vip_regressions}</td>
                      <td>
                        {row.passes_safety_guard ? (
                          <span className="guard-table-cell tone-text-allow">
                            <Check size={14} strokeWidth={2} aria-hidden="true" />
                            <span>Passes</span>
                          </span>
                        ) : (
                          <span className="guard-table-cell text-muted">
                            — Doesn&apos;t address the risk
                          </span>
                        )}
                      </td>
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
