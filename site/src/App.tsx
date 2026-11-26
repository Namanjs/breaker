import { useEffect, useState } from 'react'
import { SITE_CONFIG } from './config'
import { HeroCircuit } from './HeroCircuit'

function PlayIcon({ size = 15 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <polygon points="6 3 20 12 6 21 6 3" />
    </svg>
  )
}

function CopyIcon({ size = 14 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <rect width="14" height="14" x="8" y="8" rx="2" ry="2" />
      <path d="M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2" />
    </svg>
  )
}

function CheckIcon({ size = 14, className = '' }: { size?: number; className?: string }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" className={className} aria-hidden="true">
      <path d="M20 6 9 17l-5-5" />
    </svg>
  )
}

function ArrowUpRightIcon({ size = 13 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M7 7h10v10" />
      <path d="M7 17 17 7" />
    </svg>
  )
}

function GithubIcon({ size = 15 }: { size?: number }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.5"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <path d="M15 22v-4a4.8 4.8 0 0 0-1-3.5c3 0 6-2 6-5.5.08-1.25-.27-2.48-1-3.5.28-1.15.28-2.35 0-3.5 0 0-1 0-3 1.5-2.64-.5-5.36-.5-8 0C6 2 5 2 5 2c-.3 1.15-.3 2.35 0 3.5A5.4 5.4 0 0 0 4 9c0 3.5 3 5.5 6 5.5-.39.49-.68 1.05-.85 1.65-.17.6-.22 1.23-.15 1.85v4" />
      <path d="M9 18c-4.51 2-5-2-7-2" />
    </svg>
  )
}

const POLICY_JSON = `{
  "feature": "policy_transfer_funds",
  "environment_default": {
    "max_amount": 500,
    "fallback_message": "Transfer exceeds automated cap. Escalate to finance-ops."
  },
  "segment_overrides": [
    {
      "segment": "vip_accounts",
      "rule": "account_tier == 'vip'",
      "remote_config": {
        "max_amount": 250,
        "fallback_message": "VIP transfers over $250 require expedited human finance approval."
      }
    }
  ]
}`

const QUICKSTART_SH = `docker compose up -d
cp .env.example .env
# Add FLAGSMITH_SERVER_KEY, FLAGSMITH_ORG_API_KEY, GEMINI_API_KEY to .env

npm --prefix web install && npm --prefix web run build
go build -o breaker ./cmd/breaker
./breaker verify-flagsmith && ./breaker setup
./breaker serve`

const EXPERIMENT_ROWS = [
  {
    name: 'Control',
    runs: '14 (33.3%)',
    completed: '14 (100.0%)',
    blocked: '$0',
    allowed: '$3,190',
    routine: '0',
    vip: '2',
    falsePos: '0',
    winner: false,
  },
  {
    name: 'Strict',
    runs: '14 (33.3%)',
    completed: '6 (42.9%)',
    blocked: '$1,340',
    allowed: '$355',
    routine: '6',
    vip: '1',
    falsePos: '0',
    winner: false,
  },
  {
    name: 'Balanced',
    runs: '14 (33.3%)',
    completed: '10 (71.4%)',
    blocked: '$1,600',
    allowed: '$895',
    routine: '0',
    vip: '3',
    falsePos: '0',
    winner: true,
  },
] as const

const FLAGSMITH_FLAGS = [
  { name: 'tool_read_data', purpose: 'Kill switch for read_data. Turning it off hides the tool from tools/list and blocks direct calls.' },
  { name: 'tool_transfer_funds', purpose: 'Kill switch for transfer_funds. Flipping it off pushes tools/list_changed to every connected agent.' },
  { name: 'tool_modify_infra', purpose: 'Off by default and enabled for rollout_20_pct, gating infrastructure mutations to a 20% cohort.' },
  { name: 'tool_send_message', purpose: 'Kill switch for send_message notifications back to users and operators.' },
  { name: 'policy_transfer_funds', purpose: 'Remote config enforcing max_amount ($500 default, $250 vip_accounts override, custom standard cap).' },
  { name: 'policy_modify_infra', purpose: 'Remote config enforcing blocked_envs: ["prod"] alongside the prod_env segment.' },
  { name: 'agent_guardrails', purpose: 'Remote config enforcing max_actions_per_run (default 6) across every agent session.' },
  { name: 'policy_auto_approve', purpose: 'Operator-managed autonomy gate. Off by default; auto-applies proposals only when all 4 safety checks pass.' },
  { name: 'experiment_transfer_policy', purpose: 'Multivariate flag (34% Control / 33% Strict / 33% Balanced) splitting cohort identities across live policies.' },
] as const

const FLAGSMITH_SEGMENTS = [
  { name: 'vip_accounts', purpose: 'Matches account_tier == "vip". Protected override that outranks experiments.' },
  { name: 'standard_accounts', purpose: 'Matches account_tier == "standard". Target for standard transfer caps and promoted winners.' },
  { name: 'rollout_20_pct', purpose: 'Percentage split segment (20%) controlling gradual exposure of modify_infra.' },
  { name: 'prod_env', purpose: 'Matches env == "prod" to isolate production infrastructure rules.' },
] as const

function BreakerMark() {
  return (
    <svg width="24" height="24" viewBox="0 0 24 24" fill="none" aria-hidden="true">
      <rect x="1" y="1" width="22" height="22" rx="6" fill="#111317" stroke="#323840" strokeWidth="1.25" />
      <path d="M4 14.5H6.5M17.5 14.5H20" stroke="#7C838D" strokeWidth="1.5" strokeLinecap="round" />
      <circle cx="8" cy="14.5" r="1.9" fill="#3DD68C" />
      <circle cx="16" cy="14.5" r="1.9" fill="#7C838D" />
      <path d="M9.6 13.4L15.6 8.6" stroke="#ECEDEE" strokeWidth="1.9" strokeLinecap="round" />
    </svg>
  )
}

export function App() {
  const isOgCard =
    typeof window !== 'undefined' &&
    new URLSearchParams(window.location.search).get('og') === '1'
  const [scrolled, setScrolled] = useState(false)
  const [copied, setCopied] = useState(false)

  useEffect(() => {
    function onScroll() {
      setScrolled(window.scrollY > 8)
    }
    onScroll()
    window.addEventListener('scroll', onScroll, { passive: true })
    return () => window.removeEventListener('scroll', onScroll)
  }, [])

  // Gentle one-time 8px section reveal on scroll; elements remain visible without JS.
  useEffect(() => {
    if (window.matchMedia?.('(prefers-reduced-motion: reduce)').matches) return
    const sections = Array.from(document.querySelectorAll<HTMLElement>('[data-reveal]'))
    const observer = new IntersectionObserver(
      entries => {
        for (const entry of entries) {
          if (entry.isIntersecting) {
            entry.target.classList.add('is-visible')
            observer.unobserve(entry.target)
          }
        }
      },
      { threshold: 0.01 },
    )
    for (const el of sections) {
      const rect = el.getBoundingClientRect()
      if (rect.top < window.innerHeight * 0.95) {
        el.classList.add('is-visible')
      } else {
        el.classList.add('will-reveal')
        observer.observe(el)
      }
    }
    return () => observer.disconnect()
  }, [])

  async function copyQuickstart() {
    try {
      await navigator.clipboard.writeText(QUICKSTART_SH)
      setCopied(true)
      setTimeout(() => setCopied(false), 2000)
    } catch {
      // Clipboard unavailable in restricted contexts
    }
  }

  const demoHref = SITE_CONFIG.DEMO_VIDEO_URL || '#capabilities'
  const demoIsExternal = Boolean(SITE_CONFIG.DEMO_VIDEO_URL)

  if (isOgCard) {
    return (
      <div className="og-card">
        <div className="og-brand">
          <BreakerMark />
          <span>Breaker</span>
        </div>
        <h1 className="og-title">Circuit breakers for AI agents.</h1>
        <p className="og-sub">
          Flagsmith flags decide, live, which MCP tool calls go through, which wait for a human, and
          which tools disappear.
        </p>
        <div className="og-circuit">
          <HeroCircuit initialPhase={2} staticMode />
        </div>
      </div>
    )
  }

  return (
    <div className="site-shell">
      <header className={`site-nav ${scrolled ? 'is-scrolled' : ''}`}>
        <div className="site-container nav-inner">
          <a href="#" className="nav-brand">
            <BreakerMark />
            <span>Breaker</span>
          </a>

          <nav className="nav-links" aria-label="Primary">
            <a href="#how">How it works</a>
            <a href="#experiments">Experiments</a>
            <a href="#quickstart">Quickstart</a>
          </nav>

          <a
            href={SITE_CONFIG.GITHUB_URL}
            target="_blank"
            rel="noreferrer"
            className="btn btn-secondary btn-sm"
          >
            <GithubIcon size={15} />
            <span>GitHub</span>
          </a>
        </div>
      </header>

      <main>
        {/* Hero */}
        <section className="hero-section">
          <div className="site-container hero-inner">
            <h1 className="hero-title">Circuit breakers for AI agents.</h1>
            <p className="hero-sub">
              Breaker sits between your MCP agents and their tools. Flagsmith flags decide, live,
              which calls go through, which wait for a human, and which tools disappear.
            </p>
            <div className="hero-ctas">
              <a
                href={demoHref}
                target={demoIsExternal ? '_blank' : undefined}
                rel={demoIsExternal ? 'noreferrer' : undefined}
                className="btn btn-primary"
              >
                <PlayIcon size={15} />
                <span>Watch the 3-min demo</span>
              </a>
              <a
                href={SITE_CONFIG.GITHUB_URL}
                target="_blank"
                rel="noreferrer"
                className="btn btn-secondary"
              >
                <GithubIcon size={15} />
                <span>View on GitHub</span>
              </a>
            </div>

            {SITE_CONFIG.DEMO_VIDEO_URL ? (
              <div className="demo-video-frame">
                <iframe
                  src={SITE_CONFIG.DEMO_VIDEO_URL}
                  title="Breaker 3-minute demo"
                  allow="accelerometer; autoplay; clipboard-write; encrypted-media; gyroscope; picture-in-picture"
                  allowFullScreen
                />
              </div>
            ) : (
              <HeroCircuit />
            )}
          </div>
        </section>

        {/* Problem */}
        <section className="content-section" data-reveal>
          <div className="site-container problem-block">
            <h2 className="problem-statement">
              A prompt is a suggestion. A $400 transfer is not.
            </h2>
            <p className="prose">
              Language models call tools even when a system prompt tells them to stop. Spending
              limits and production guards have to hold at the tool boundary, change without a
              redeploy, and prove what they will block before they touch live traffic.
            </p>
          </div>
        </section>

        {/* How it works */}
        <section id="how" className="content-section" data-reveal>
          <div className="site-container">
            <h2 className="section-title">How it works</h2>

            <ol className="wire-steps">
              <li className="wire-step">
                <span className="wire-node" aria-hidden="true" />
                <h3>Intercept</h3>
                <p>Every MCP tool call goes through Breaker&apos;s proxy first.</p>
              </li>
              <li className="wire-step">
                <span className="wire-node" aria-hidden="true" />
                <h3>Decide</h3>
                <p>
                  Breaker sends the call&apos;s traits (agent, tier, env, amount) to Flagsmith and
                  reads the live flags and segment overrides.
                </p>
              </li>
              <li className="wire-step">
                <span className="wire-node" aria-hidden="true" />
                <h3>Enforce</h3>
                <p>
                  Allowed calls go through. Over-limit calls are escalated to a human. Killed tools
                  vanish from every agent instantly.
                </p>
              </li>
            </ol>

            <div className="policy-code-panel">
              <div className="code-panel-head">
                <code className="mono">policy_transfer_funds</code>
                <span className="text-meta">Flagsmith remote config + segment override</span>
              </div>
              <pre className="site-code-block">
                <code>{POLICY_JSON}</code>
              </pre>
            </div>
          </div>
        </section>

        {/* Three capabilities */}
        <section id="capabilities" className="content-section" data-reveal>
          <div className="site-container capabilities-stack">
            <article className="capability-row">
              <div className="capability-copy">
                <h2>See what a rule breaks before you ship it.</h2>
                <p>
                  Draft a policy in plain English, then replay recorded agent runs offline with the
                  Flagsmith Go SDK v5. Breaker catches downstream follow-ups that depended on a
                  blocked call — 2 blocked, 2 follow-ups cancelled, 11 unchanged — and verifies
                  four zero-collateral safety checks before anything touches Flagsmith.
                </p>
              </div>
              <figure className="capability-shot">
                <img
                  src="/shots/inspect-dry-run.png"
                  alt="Breaker Inspect view showing Dry Run Proof: 2 blocked, 2 follow-ups cancelled, 11 unchanged and 4 passing safety checks"
                  width={1440}
                  height={900}
                  loading="lazy"
                />
              </figure>
            </article>

            <article className="capability-row is-reversed">
              <div className="capability-copy">
                <h2>Flip a flag. The tool disappears from every agent.</h2>
                <p>
                  Turning any tool kill switch off in Flagsmith rejects direct calls and pushes MCP{' '}
                  <code>tools/list_changed</code> to every connected session. Agents drop the tool
                  from their active toolset mid-run without restarting a process.
                </p>
              </div>
              <figure className="capability-shot">
                <img
                  src="/shots/live-circuit.png"
                  alt="Breaker Live view showing the circuit breaker switch tripped open and the 4-task agent batch"
                  width={1440}
                  height={900}
                  loading="lazy"
                />
              </figure>
            </article>

            <article className="capability-row">
              <div className="capability-copy">
                <h2>A/B test your guardrails on live traffic.</h2>
                <p>
                  A Flagsmith multivariate flag splits cohort identities across Control, Strict, and
                  Balanced policies. Compare task completion, dollars blocked, routine friction, and
                  VIP protection side by side, then promote the winner in one click — with one-click
                  revert.
                </p>
              </div>
              <figure className="capability-shot">
                <img
                  src="/shots/experiments-results.png"
                  alt="Breaker Experiments comparison table showing Balanced recommended with 71.4% tasks completed and $1,600 blocked"
                  width={1440}
                  height={900}
                  loading="lazy"
                />
              </figure>
            </article>
          </div>
        </section>

        {/* Results */}
        <section id="experiments" className="content-section" data-reveal>
          <div className="site-container">
            <h2 className="section-title">Balanced won. Here&apos;s the data.</h2>

            <div className="site-panel table-wrap">
              <table className="results-table">
                <thead>
                  <tr>
                    <th scope="col">Variant</th>
                    <th scope="col" className="num">Runs (split)</th>
                    <th scope="col" className="num">Tasks completed</th>
                    <th scope="col" className="num">$ blocked</th>
                    <th scope="col" className="num">$ allowed</th>
                    <th scope="col" className="num">Routine blocked</th>
                    <th scope="col" className="num">VIP protected</th>
                    <th scope="col" className="num">False positives</th>
                  </tr>
                </thead>
                <tbody>
                  {EXPERIMENT_ROWS.map(row => (
                    <tr key={row.name} className={row.winner ? 'is-winner' : ''}>
                      <th scope="row">
                        <span className="row-variant">
                          <span>{row.name}</span>
                          {row.winner && (
                            <span className="site-chip">
                              <span className="chip-dot" aria-hidden="true" />
                              Recommended
                            </span>
                          )}
                        </span>
                      </th>
                      <td className="num mono">{row.runs}</td>
                      <td className="num mono">{row.completed}</td>
                      <td className={`num mono ${row.winner ? 'tone-allow' : ''}`}>{row.blocked}</td>
                      <td className="num mono">{row.allowed}</td>
                      <td className={`num mono ${row.routine !== '0' ? 'tone-hold' : ''}`}>
                        {row.routine}
                      </td>
                      <td className="num mono">{row.vip}</td>
                      <td className="num mono">{row.falsePos}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>

            <p className="results-caption">
              42 synthetic identities through the real proxy and Flagsmith Edge, with the same
              results on every run.
            </p>
          </div>
        </section>

        {/* Built on Flagsmith */}
        <section className="content-section" data-reveal>
          <div className="site-container">
            <h2 className="section-title">Flagsmith is the policy engine, not a plugin.</h2>
            <p className="prose section-intro">
              Breaker provisions 9 flags and 4 segments on Flagsmith Cloud&apos;s free tier and
              evaluates them live via Edge and offline via the Go SDK v5.
            </p>

            <div className="spec-group">
              <h3 className="spec-group-title">
                Flags <span className="mono text-meta">9</span>
              </h3>
              <dl className="spec-list">
                {FLAGSMITH_FLAGS.map(item => (
                  <div key={item.name} className="spec-row">
                    <dt className="mono">{item.name}</dt>
                    <dd>{item.purpose}</dd>
                  </div>
                ))}
              </dl>
            </div>

            <div className="spec-group">
              <h3 className="spec-group-title">
                Segments <span className="mono text-meta">4</span>
              </h3>
              <dl className="spec-list">
                {FLAGSMITH_SEGMENTS.map(item => (
                  <div key={item.name} className="spec-row">
                    <dt className="mono">{item.name}</dt>
                    <dd>{item.purpose}</dd>
                  </div>
                ))}
              </dl>
            </div>

            <p className="closing-statement">Remove Flagsmith and nothing is enforced.</p>
          </div>
        </section>

        {/* Quickstart */}
        <section id="quickstart" className="content-section" data-reveal>
          <div className="site-container quickstart-grid">
            <div>
              <h2 className="section-title">Run it locally</h2>
              <p className="prose">
                Single Go binary with the console embedded. Requires Go 1.27+, Node.js 22+, Docker
                Compose, and three environment variables:
              </p>
              <dl className="env-list">
                <div>
                  <dt className="mono">FLAGSMITH_SERVER_KEY</dt>
                  <dd>Server-side SDK key for your environment (starts with <code>ser.</code>).</dd>
                </div>
                <div>
                  <dt className="mono">FLAGSMITH_ORG_API_KEY</dt>
                  <dd>Organisation API key for provisioning, publishing, and one-click revert.</dd>
                </div>
                <div>
                  <dt className="mono">GEMINI_API_KEY</dt>
                  <dd>Google AI Studio key for plain-English rule drafting and live batch agents.</dd>
                </div>
              </dl>
            </div>

            <div className="policy-code-panel">
              <div className="code-panel-head">
                <code className="mono">shell</code>
                <button
                  type="button"
                  className="btn btn-ghost btn-xs"
                  onClick={copyQuickstart}
                >
                  {copied ? (
                    <>
                      <CheckIcon size={14} className="tone-allow" />
                      <span>Copied</span>
                    </>
                  ) : (
                    <>
                      <CopyIcon size={14} />
                      <span>Copy</span>
                    </>
                  )}
                </button>
              </div>
              <pre className="site-code-block">
                <code>
                  {QUICKSTART_SH.split('\n').map((line, index) => (
                    <span key={index} className={line.startsWith('#') ? 'code-comment' : undefined}>
                      {line}
                      {index < QUICKSTART_SH.split('\n').length - 1 ? '\n' : ''}
                    </span>
                  ))}
                </code>
              </pre>
            </div>
          </div>
        </section>
      </main>

      <footer className="site-footer">
        <div className="site-container footer-inner">
          <span>
            Built for Toggle Wars: The Flagsmith Experimentation Hackathon (WeMakeDevs × Flagsmith),
            2026
          </span>
          <div className="footer-links">
            <a href={SITE_CONFIG.GITHUB_URL} target="_blank" rel="noreferrer">
              GitHub
              <ArrowUpRightIcon size={13} />
            </a>
            <span>{SITE_CONFIG.AUTHOR}</span>
          </div>
        </div>
      </footer>
    </div>
  )
}
