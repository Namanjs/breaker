import { useEffect, useState } from 'react'

type Phase = 0 | 1 | 2 | 3

const PHASE_DURATIONS: Record<Phase, number> = {
  0: 2100, // read_data REC-1001 passes
  1: 2100, // transfer_funds $35 passes
  2: 2600, // transfer_funds $400 trips breaker & returns amber
  3: 2400, // tool_transfer_funds flips OFF & vanishes from Tools
}

export function HeroCircuit() {
  const [phase, setPhase] = useState<Phase>(() => {
    if (typeof window !== 'undefined' && window.matchMedia?.('(prefers-reduced-motion: reduce)').matches) {
      return 3
    }
    return 0
  })

  useEffect(() => {
    const mq = window.matchMedia?.('(prefers-reduced-motion: reduce)')
    if (mq?.matches) {
      setPhase(3)
      return
    }
    const timer = setTimeout(() => {
      setPhase(current => ((current + 1) % 4) as Phase)
    }, PHASE_DURATIONS[phase])
    return () => clearTimeout(timer)
  }, [phase])

  const isAllow = phase === 0 || phase === 1
  const isBlocked = phase === 2
  const isKilled = phase === 3
  const switchOpen = isBlocked || isKilled

  const packetText =
    phase === 0
      ? 'read_data REC-1001'
      : phase === 1
        ? 'transfer_funds $35'
        : phase === 2
          ? 'transfer_funds $400'
          : ''

  const leftWire = isAllow ? 'var(--allow)' : isBlocked ? 'var(--block)' : 'var(--line-strong)'
  const rightWire = switchOpen ? 'var(--line)' : 'var(--allow)'

  const agentSub =
    phase === 0
      ? 'finance-bot · reading record'
      : phase === 1
        ? 'finance-bot · $35 credit'
        : phase === 2
          ? 'finance-bot · escalated'
          : 'finance-bot · tool dropped'

  const breakerSub = isBlocked
    ? 'Tripped · $400 over $50 cap'
    : isKilled
      ? 'Open · kill switch off'
      : 'Closed · Guarding /mcp'

  const flagsmithSub = isKilled
    ? 'tool_transfer_funds · OFF'
    : phase === 0
      ? 'tool_read_data · ON'
      : 'policy_transfer_funds · $50 cap'

  const toolsSub =
    phase === 0
      ? 'Executed read_data'
      : phase === 1
        ? 'Executed transfer_funds'
        : phase === 2
          ? 'Protected · bypassed'
          : 'transfer_funds removed'

  return (
    <div className="hero-circuit-shell">
      <div className="sr-only" aria-live="polite">
        {breakerSub}
      </div>

      <svg
        className="hero-circuit-svg"
        viewBox="0 0 1080 210"
        role="img"
        aria-label="Animated circuit diagram: Agent to Breaker to Flagsmith to Tools. Allowed calls flow green, over-limit calls trip the breaker open and escalate to a human, and flipping a Flagsmith kill switch removes the tool."
      >
        {/* Main horizontal wire: Agent -> Breaker */}
        <line
          x1="136"
          y1="74"
          x2="366"
          y2="74"
          stroke={leftWire}
          strokeWidth="2"
          strokeLinecap="round"
          className="hc-seg"
        />

        {/* Breaker -> Flagsmith */}
        <line
          x1="434"
          y1="74"
          x2="664"
          y2="74"
          stroke={rightWire}
          strokeWidth="2"
          strokeLinecap="round"
          strokeDasharray={switchOpen ? '5 6' : undefined}
          className="hc-seg"
        />

        {/* Flagsmith -> Tools */}
        <line
          x1="696"
          y1="74"
          x2="944"
          y2="74"
          stroke={rightWire}
          strokeWidth="2"
          strokeLinecap="round"
          strokeDasharray={switchOpen ? '5 6' : undefined}
          className="hc-seg"
        />

        {/* Policy signal wire from Flagsmith to Breaker */}
        <path
          d="M 680 90 L 680 120 L 400 120 L 400 94"
          fill="none"
          stroke={isKilled ? 'var(--block)' : 'var(--line)'}
          strokeWidth="1.25"
          strokeDasharray="3 4"
          className="hc-seg"
        />

        {/* Escalation return path in phase 2 */}
        {isBlocked && (
          <g className="hc-escalation">
            <path
              d="M 372 88 C 330 126, 180 126, 134 88"
              fill="none"
              stroke="var(--hold)"
              strokeWidth="1.75"
              strokeDasharray="4 4"
            />
            <polygon points="130,84 140,86 135,94" fill="var(--hold)" />
            <g transform="translate(252, 128)">
              <rect
                x="-118"
                y="-12"
                width="236"
                height="24"
                rx="12"
                fill="#111317"
                stroke="rgba(245, 181, 71, 0.35)"
                strokeWidth="1"
              />
              <text
                x="0"
                y="4"
                textAnchor="middle"
                fill="var(--hold)"
                fontSize="11.5"
                fontWeight="600"
                fontFamily="var(--font-sans)"
              >
                Escalated to human · over $50 cap
              </text>
            </g>
          </g>
        )}

        {/* Flagsmith kill-switch toggle pill above Flagsmith station */}
        <g transform="translate(680, 16)">
          <rect
            x="-96"
            y="-14"
            width="192"
            height="26"
            rx="13"
            fill="#111317"
            stroke={isKilled ? 'rgba(255, 92, 97, 0.45)' : 'var(--line)'}
            strokeWidth="1"
          />
          <text
            x="-82"
            y="3"
            fill="var(--text-2)"
            fontSize="11"
            fontFamily="var(--font-mono)"
          >
            tool_transfer_funds
          </text>
          {/* Toggle track */}
          <rect
            x="56"
            y="-8"
            width="28"
            height="14"
            rx="7"
            fill={isKilled ? 'rgba(255, 92, 97, 0.25)' : 'rgba(61, 214, 140, 0.25)'}
          />
          <circle
            cx={isKilled ? '63' : '77'}
            cy="-1"
            r="5"
            fill={isKilled ? 'var(--block)' : 'var(--allow)'}
            className="hc-knob"
          />
        </g>

        {/* Active tool badge above Tools station — fades out in phase 3 */}
        <g transform="translate(960, 16)" className={`hc-tool-badge ${isKilled ? 'is-gone' : ''}`}>
          <rect
            x="-60"
            y="-12"
            width="120"
            height="22"
            rx="6"
            fill="#171A1F"
            stroke={isKilled ? 'rgba(255, 92, 97, 0.35)' : 'var(--line)'}
            strokeWidth="1"
          />
          <text
            x="0"
            y="3"
            textAnchor="middle"
            fill={isKilled ? 'var(--text-3)' : 'var(--text-2)'}
            fontSize="11"
            fontFamily="var(--font-mono)"
            textDecoration={isKilled ? 'line-through' : 'none'}
          >
            transfer_funds
          </text>
        </g>

        {/* Travelling packet */}
        {packetText && (
          <g
            key={phase}
            className={`hc-packet ${isBlocked ? 'is-blocked' : 'is-allowed'}`}
          >
            <rect
              x="-76"
              y="-13"
              width="152"
              height="24"
              rx="12"
              fill="#171A1F"
              stroke={isBlocked ? 'var(--block)' : 'var(--allow)'}
              strokeWidth="1.25"
            />
            <circle
              cx="-62"
              cy="-1"
              r="3"
              fill={isBlocked ? 'var(--block)' : 'var(--allow)'}
            />
            <text
              x="6"
              y="3"
              textAnchor="middle"
              fill="var(--text)"
              fontSize="11"
              fontFamily="var(--font-mono)"
            >
              {packetText}
            </text>
          </g>
        )}

        {/* Station 1: Agent */}
        <g transform="translate(120, 74)">
          <circle r="15" fill="var(--panel)" stroke="var(--line-strong)" strokeWidth="1.75" />
          <circle r="4.5" fill={isBlocked ? 'var(--hold)' : isAllow ? 'var(--allow)' : 'var(--text-3)'} />
        </g>

        {/* Station 2: Breaker switch */}
        <g transform="translate(400, 74)">
          <circle
            cx="-34"
            cy="0"
            r="5"
            fill="var(--panel)"
            stroke={switchOpen ? 'var(--block)' : 'var(--allow)'}
            strokeWidth="2"
          />
          <circle
            cx="34"
            cy="0"
            r="5"
            fill="var(--panel)"
            stroke={switchOpen ? 'var(--line-strong)' : 'var(--allow)'}
            strokeWidth="2"
          />
          <g transform="translate(-34, 0)">
            <g className={`hc-lever ${switchOpen ? 'is-open' : ''}`}>
              <line
                x1="0"
                y1="0"
                x2="68"
                y2="0"
                stroke={switchOpen ? 'var(--block)' : 'var(--allow)'}
                strokeWidth="3.2"
                strokeLinecap="round"
              />
            </g>
          </g>
        </g>

        {/* Station 3: Flagsmith */}
        <g transform="translate(680, 74)">
          <circle
            r="15"
            fill="var(--panel)"
            stroke={isKilled ? 'var(--block)' : 'var(--line-strong)'}
            strokeWidth="1.75"
          />
          <circle r="4.5" fill={isKilled ? 'var(--block)' : 'var(--allow)'} />
        </g>

        {/* Station 4: Tools */}
        <g transform="translate(960, 74)">
          <circle
            r="15"
            fill={isAllow ? 'var(--allow-bg)' : 'var(--panel)'}
            stroke={isAllow ? 'var(--allow)' : 'var(--line)'}
            strokeWidth="1.75"
            className="hc-seg"
          />
          <circle r="4.5" fill={isAllow ? 'var(--allow)' : 'var(--text-3)'} />
        </g>

        {/* Desktop station labels inside SVG */}
        <g className="hc-svg-labels">
          {[
            { x: 120, title: 'Agent', sub: agentSub, tone: 'var(--text-2)' },
            { x: 400, title: 'Breaker', sub: breakerSub, tone: switchOpen ? 'var(--block)' : 'var(--text-2)' },
            { x: 680, title: 'Flagsmith', sub: flagsmithSub, tone: isKilled ? 'var(--block)' : 'var(--text-2)' },
            { x: 960, title: 'Tools', sub: toolsSub, tone: isAllow ? 'var(--allow)' : 'var(--text-2)' },
          ].map(station => (
            <g key={station.title} transform={`translate(${station.x}, 168)`}>
              <text
                x="0"
                y="0"
                textAnchor="middle"
                fill="var(--text)"
                fontSize="14"
                fontWeight="600"
                fontFamily="var(--font-sans)"
              >
                {station.title}
              </text>
              <text
                x="0"
                y="21"
                textAnchor="middle"
                fill={station.tone}
                fontSize="12"
                fontFamily="var(--font-sans)"
              >
                {station.sub}
              </text>
            </g>
          ))}
        </g>
      </svg>

      {/* Mobile station labels below the wire (<640px) */}
      <div className="hc-mobile-labels" aria-hidden="true">
        <div>
          <strong>Agent</strong>
          <span>{agentSub}</span>
        </div>
        <div>
          <strong>Breaker</strong>
          <span className={switchOpen ? 'tone-block' : ''}>{breakerSub}</span>
        </div>
        <div>
          <strong>Flagsmith</strong>
          <span className={isKilled ? 'tone-block' : ''}>{flagsmithSub}</span>
        </div>
        <div>
          <strong>Tools</strong>
          <span className={isAllow ? 'tone-allow' : ''}>{toolsSub}</span>
        </div>
      </div>
    </div>
  )
}
