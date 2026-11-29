import { Check, Copy, GitCompare, Pause, Play, ShieldCheck, ZapOff } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { BreakerMark } from "../components/BreakerMark";

const buttonMotion =
  "transition-[background-color,border-color,color,scale,transform] duration-150 ease-out active:scale-[0.98] motion-reduce:active:scale-100 motion-reduce:transition-none";

const quickstartCommands = [
  "git clone https://github.com/Namanjs/breaker && cd breaker",
  "cp .env.example .env   # add Flagsmith & Gemini keys",
  "docker compose up -d --wait",
  "go run ./cmd/breaker setup",
  "go run ./cmd/breaker serve",
].join("\n");

interface WorkflowStep {
  number: string;
  title: string;
  dotColor: string;
  tag: string;
  body: string;
}

const workflowSteps: WorkflowStep[] = [
  {
    number: "01",
    title: "Intercept",
    dotColor: "#38bdf8",
    tag: "GATEWAY",
    body: "Route your AI agents through Breaker. Every tool call is checked against your live Flagsmith rules and logged automatically.",
  },
  {
    number: "02",
    title: "Test Before Flipping",
    dotColor: "#f59e0b",
    tag: "DRY RUN",
    body: "Write a rule in plain English and test it on past agent runs to see what gets blocked — before anything changes live.",
  },
  {
    number: "03",
    title: "Approve Safely",
    dotColor: "#ef4444",
    tag: "SAFETY GATE",
    body: "Every change waits in a review queue with a clear preview so a second person can sign off before it goes live.",
  },
  {
    number: "04",
    title: "Verify & Roll Back",
    dotColor: "#22c55e",
    tag: "LIVE CHECK",
    body: "Watch live traffic confirm your new rule works as expected, or undo it in one click if anything looks off.",
  },
];

interface SimulatorScenario {
  id: string;
  tool: string;
  target: string;
  payload: string;
  flagKey: string;
  allowed: boolean;
  latency: string;
  reason: string;
  upstreamAction: string;
}

const scenarios: SimulatorScenario[] = [
  {
    id: "read-cache-prod",
    tool: "read_cache_status",
    target: "prod",
    payload: 'read_cache_status({ env: "prod" })',
    flagKey: "policy_read_cache_status",
    allowed: true,
    latency: "12ms",
    reason: "Read-only tool · passed",
    upstreamAction: "Forwarded to infra upstream",
  },
  {
    id: "purge-cache-staging",
    tool: "purge_cache",
    target: "staging",
    payload: 'purge_cache({ env: "staging" })',
    flagKey: "policy_purge_cache",
    allowed: true,
    latency: "18ms",
    reason: "Staging allowed by policy",
    upstreamAction: "Forwarded to infra upstream",
  },
  {
    id: "purge-cache-prod",
    tool: "purge_cache",
    target: "prod",
    payload: 'purge_cache({ env: "prod" })',
    flagKey: "policy_purge_cache",
    allowed: false,
    latency: "9ms",
    reason: "Blocked in prod · Escalated to SRE",
    upstreamAction: "Zero upstream execution",
  },
  {
    id: "post-incident-general",
    tool: "post_incident_update",
    target: "#general",
    payload: 'post_incident_update({ channel: "#general" })',
    flagKey: "policy_post_incident_update",
    allowed: false,
    latency: "11ms",
    reason: "Channel not in #ops · Blocked before send",
    upstreamAction: "Zero upstream execution",
  },
];

const capabilities = [
  { icon: ZapOff, label: "Instant Flagsmith kill switches" },
  { icon: GitCompare, label: "Works with any custom MCP tool" },
  { icon: ShieldCheck, label: "Zero lock-in, single Go binary" },
];

const footerColumns = [
  {
    heading: "PRODUCT",
    links: [
      { label: "Home", href: "#home", external: false },
      { label: "Preview", href: "#preview", external: false },
      { label: "How it works", href: "#how-it-works", external: false },
      { label: "Quickstart", href: "#quickstart", external: false },
    ],
  },
  {
    heading: "RESOURCES",
    links: [
      { label: "Documentation", href: "https://github.com/Namanjs/breaker#readme", external: true },
      { label: "Flagsmith", href: "https://www.flagsmith.com", external: true },
      { label: "Toggle Wars", href: "https://www.flagsmith.com", external: true },
    ],
  },
  {
    heading: "CONNECT",
    links: [
      { label: "GitHub", href: "https://github.com/Namanjs/breaker", external: true, icon: "github" as const },
      { label: "namanagarwal686@gmail.com", href: "mailto:namanagarwal686@gmail.com", external: false, icon: "gmail" as const },
    ],
  },
];

function RailJoints() {
  return (
    <div aria-hidden="true" className="pointer-events-none">
      <span className="absolute -top-[2px] left-[calc(var(--side-inset)-2px)] z-30 size-1 bg-[#464646]" />
      <span className="absolute -top-[2px] right-[calc(var(--side-inset)-2px)] z-30 size-1 bg-[#464646]" />
    </div>
  );
}

function CircuitBreakerSwitch({ allowed }: { allowed: boolean }) {
  const accent = allowed ? "#22c55e" : "#ef4444";
  return (
    <svg
      width="68"
      height="26"
      viewBox="0 0 68 26"
      fill="none"
      aria-hidden="true"
      className="shrink-0"
    >
      <line x1="2" y1="18" x2="16" y2="18" stroke="#464646" strokeWidth="1.5" strokeLinecap="round" />
      <line x1="52" y1="18" x2="66" y2="18" stroke="#464646" strokeWidth="1.5" strokeLinecap="round" />
      <g
        style={{
          transformOrigin: "18px 18px",
          transform: allowed ? "rotate(0deg)" : "rotate(-30deg)",
          transition: "transform 280ms cubic-bezier(0.22, 1, 0.36, 1)",
        }}
        className="motion-reduce:transition-none"
      >
        <line
          x1="18"
          y1="18"
          x2="50"
          y2="18"
          stroke={accent}
          strokeWidth="2.2"
          strokeLinecap="round"
        />
      </g>
      <circle cx="18" cy="18" r="3" fill={accent} />
      <circle cx="50" cy="18" r="3" fill={allowed ? "#22c55e" : "#525252"} />
    </svg>
  );
}

function CircuitBreakerSimulator() {
  const [activeIndex, setActiveIndex] = useState(0);
  const [prefersReducedMotion, setPrefersReducedMotion] = useState(false);
  const [autoPlay, setAutoPlay] = useState(true);
  const [isInView, setIsInView] = useState(false);
  const simulatorRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    const mediaQuery = window.matchMedia("(prefers-reduced-motion: reduce)");
    const syncPreference = () => {
      setPrefersReducedMotion(mediaQuery.matches);
      if (mediaQuery.matches) {
        setAutoPlay(false);
      }
    };
    syncPreference();
    mediaQuery.addEventListener("change", syncPreference);
    return () => mediaQuery.removeEventListener("change", syncPreference);
  }, []);

  useEffect(() => {
    const node = simulatorRef.current;
    if (!node || typeof IntersectionObserver === "undefined") {
      setIsInView(true);
      return;
    }

    const observer = new IntersectionObserver(
      (entries) => {
        const entry = entries[0];
        if (entry) {
          setIsInView(entry.isIntersecting);
        }
      },
      { threshold: 0.05 },
    );
    observer.observe(node);
    return () => observer.disconnect();
  }, []);

  useEffect(() => {
    if (!autoPlay || prefersReducedMotion || !isInView) return;
    const interval = window.setInterval(() => {
      setActiveIndex((prev) => (prev + 1) % scenarios.length);
    }, 3500);
    return () => window.clearInterval(interval);
  }, [autoPlay, prefersReducedMotion, isInView]);

  const active = scenarios[activeIndex] ?? scenarios[0];
  const signalColor = active.allowed ? "#22c55e" : "#ef4444";
  const animatePulses = isInView && !prefersReducedMotion;

  const handleSelectScenario = (index: number) => {
    setActiveIndex(index);
    setAutoPlay(false);
  };

  return (
    <div
      ref={simulatorRef}
      className="mt-6 overflow-hidden rounded-lg border border-[#242424] bg-[#0a0a0a]"
      aria-label="Interactive Breaker circuit simulator"
    >
      {/* Simulator top bar */}
      <div className="flex items-center justify-between gap-2 border-b border-[#242424] px-4 py-2.5">
        <div className="flex items-center gap-2">
          <span
            className="size-1.5 shrink-0 rounded-full transition-colors duration-200"
            style={{ backgroundColor: signalColor }}
            aria-hidden="true"
          />
          <span className="font-mono text-[11px] uppercase tracking-[0.1em] text-[#888]">
            live circuit simulator
          </span>
        </div>
        <button
          type="button"
          onClick={() => setAutoPlay((prev) => !prev)}
          disabled={prefersReducedMotion}
          aria-pressed={autoPlay}
          className={`inline-flex h-6 cursor-pointer items-center gap-1.5 rounded border border-[#262626] bg-[#0d0d0d] px-2 font-mono text-[10.5px] text-[#a3a3a3] hover:border-[#404040] hover:text-[#f2f2f2] disabled:cursor-default disabled:opacity-50 ${buttonMotion}`}
        >
          {autoPlay ? (
            <>
              <Pause className="size-2.5" aria-hidden="true" />
              Auto
            </>
          ) : (
            <>
              <Play className="size-2.5" aria-hidden="true" />
              Paused
            </>
          )}
        </button>
      </div>

      {/* 4 clickable live scenarios */}
      <div
        role="group"
        aria-label="Live tool call scenarios"
        className="grid grid-cols-2 gap-1.5 border-b border-[#242424] bg-[#070707] p-2.5 sm:grid-cols-4"
      >
        {scenarios.map((scenario, index) => {
          const isSelected = index === activeIndex;
          const dotColor = scenario.allowed ? "#22c55e" : "#ef4444";
          return (
            <button
              key={scenario.id}
              type="button"
              aria-pressed={isSelected}
              onClick={() => handleSelectScenario(index)}
              className={`flex cursor-pointer flex-col items-start rounded border px-2.5 py-2 text-left transition-colors duration-150 motion-reduce:transition-none ${
                isSelected
                  ? "border-[#3c3c3c] bg-[#141414] text-[#f5f5f5]"
                  : "border-[#1c1c1c] bg-[#0b0b0b] text-[#888] hover:border-[#2e2e2e] hover:text-[#d4d4d4]"
              }`}
            >
              <span className="flex w-full items-center justify-between gap-1.5">
                <span className="truncate font-mono text-[11px] font-medium">
                  {scenario.tool}
                </span>
                <span
                  className="size-1.5 shrink-0 rounded-full"
                  style={{ backgroundColor: dotColor }}
                  aria-hidden="true"
                />
              </span>
              <span className="mt-1 font-mono text-[10px] text-[#6b7280]">
                {scenario.target}
              </span>
            </button>
          );
        })}
      </div>

      {/* Animated Circuit Path */}
      <div className="p-4 sm:p-5">
        {/* Node 1: AI Agent */}
        <div className="mx-auto max-w-[360px] rounded-md border border-[#262626] bg-[#0d0d0d] px-3.5 py-2.5">
          <div className="flex items-center justify-between gap-2">
            <span className="flex items-center gap-2 text-[12.5px] font-medium text-[#f2f2f2]">
              <span className="size-1.5 shrink-0 rounded-full bg-[#38bdf8]" aria-hidden="true" />
              AI Agent
            </span>
            <span className="font-mono text-[10px] uppercase tracking-[0.08em] text-[#737373]">
              tools/call
            </span>
          </div>
          <p className="mt-1 truncate font-mono text-[11px] text-[#a3a3a3]">
            {active.payload}
          </p>
        </div>

        {/* Vertical trace: AI Agent -> Breaker Gateway */}
        <div className="flex justify-center" aria-hidden="true">
          <svg className="h-7 w-8" viewBox="0 0 32 28" fill="none">
            <path d="M16 0V28" stroke="#3c3c3c" strokeWidth="1" vectorEffect="non-scaling-stroke" />
            <rect x="14" y="12" width="4" height="4" fill="#464646" />
            {animatePulses && (
              <circle
                key={`in-${active.id}`}
                cx="16"
                cy="0"
                r="2.5"
                fill="#38bdf8"
                className="sim-pulse-in"
              />
            )}
          </svg>
        </div>

        {/* Node 2: Breaker Gateway + Mechanical Switch + Flagsmith Edge */}
        <div className="rounded-md border border-[#3c3c3c] bg-[#070707] p-3">
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-[1.2fr_auto_1fr] sm:items-center">
            <div className="rounded border border-[#242424] bg-[#0d0d0d] px-3 py-2.5">
              <div className="flex items-center justify-between gap-2">
                <span className="flex items-center gap-2 text-[12.5px] font-semibold tracking-[-0.01em] text-[#f5f5f5]">
                  <BreakerMark size={15} />
                  Breaker Gateway
                </span>
                <span
                  className={`font-mono text-[10px] uppercase tracking-[0.08em] ${
                    active.allowed ? "text-[#22c55e]" : "text-[#ef4444]"
                  }`}
                >
                  {active.allowed ? "Closed" : "Tripped"}
                </span>
              </div>
              <div className="mt-2 flex items-center justify-between gap-2 border-t border-[#1c1c1c] pt-2">
                <CircuitBreakerSwitch allowed={active.allowed} />
                <span className="font-mono text-[11px] text-[#888]">
                  {active.latency}
                </span>
              </div>
            </div>

            {/* Sync connector: Gateway <-> Flagsmith Edge */}
            <div className="flex items-center justify-center" aria-hidden="true">
              <svg className="hidden h-4 w-8 sm:block" viewBox="0 0 32 16" fill="none">
                <path
                  d="M0 8H32"
                  stroke="#3c3c3c"
                  strokeWidth="1"
                  strokeDasharray="3 2"
                  vectorEffect="non-scaling-stroke"
                />
                <rect x="14" y="6" width="4" height="4" fill="#464646" />
                {animatePulses && (
                  <circle
                    key={`sync-${active.id}`}
                    cx="0"
                    cy="8"
                    r="2"
                    fill="#f59e0b"
                    className="sim-pulse-sync"
                  />
                )}
              </svg>
              <svg className="h-5 w-4 sm:hidden" viewBox="0 0 16 20" fill="none">
                <path
                  d="M8 0V20"
                  stroke="#3c3c3c"
                  strokeWidth="1"
                  strokeDasharray="3 2"
                  vectorEffect="non-scaling-stroke"
                />
                <rect x="6" y="8" width="4" height="4" fill="#464646" />
              </svg>
            </div>

            <div className="rounded border border-[#242424] bg-[#0d0d0d] px-3 py-2.5">
              <div className="flex items-center justify-between gap-2">
                <span className="flex items-center gap-2 text-[12px] font-medium text-[#e5e5e5]">
                  <span className="size-1.5 shrink-0 rounded-full bg-[#f59e0b]" aria-hidden="true" />
                  Flagsmith Edge
                </span>
                <span className="font-mono text-[10px] uppercase tracking-[0.08em] text-[#737373]">
                  Live
                </span>
              </div>
              <p className="mt-2 truncate font-mono text-[11px] text-[#a3a3a3]">
                {active.flagKey}
              </p>
            </div>
          </div>
        </div>

        {/* Orthogonal Split Traces: Gateway -> Allowed / Blocked */}
        <div className="hidden sm:block" aria-hidden="true">
          <svg className="h-10 w-full" viewBox="0 0 400 40" preserveAspectRatio="none" fill="none">
            <path
              d="M200 0V18H100V40"
              stroke={active.allowed ? "#22c55e" : "#262626"}
              strokeWidth={active.allowed ? "1.5" : "1"}
              vectorEffect="non-scaling-stroke"
            />
            <path
              d="M200 0V18H300V40"
              stroke={!active.allowed ? "#ef4444" : "#262626"}
              strokeWidth={!active.allowed ? "1.5" : "1"}
              vectorEffect="non-scaling-stroke"
            />
            <rect x="198" y="16" width="4" height="4" fill="#464646" />
            {animatePulses && (
              <circle
                key={`out-${active.id}`}
                cx="200"
                cy="0"
                r="3"
                fill={signalColor}
                className={active.allowed ? "sim-pulse-out-allowed" : "sim-pulse-out-blocked"}
              />
            )}
          </svg>
        </div>
        <div className="flex justify-center sm:hidden" aria-hidden="true">
          <svg className="h-6 w-6" viewBox="0 0 24 24" fill="none">
            <path d="M12 0V24" stroke={signalColor} strokeWidth="1.25" vectorEffect="non-scaling-stroke" />
            <rect x="10" y="10" width="4" height="4" fill="#464646" />
          </svg>
        </div>

        {/* Outcome Branches */}
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          {/* Branch A: Allowed -> Tool Executed */}
          <div
            className={`rounded-md border p-3 transition-all duration-200 motion-reduce:transition-none ${
              active.allowed
                ? "border-[#22c55e]/50 bg-[#0b120d]"
                : "border-[#1f1f1f] bg-[#080808] opacity-45"
            }`}
          >
            <div className="flex items-center justify-between gap-2">
              <span className="flex items-center gap-2 font-mono text-[11.5px] font-medium text-[#f2f2f2]">
                <span className="size-1.5 shrink-0 rounded-full bg-[#22c55e]" aria-hidden="true" />
                Allowed → Tool Executed
              </span>
              <span className="font-mono text-[10px] uppercase tracking-[0.08em] text-[#22c55e]">
                {active.allowed ? active.latency : "Standby"}
              </span>
            </div>
            <p className="mt-2 font-mono text-[11px] text-[#a3a3a3]">
              {active.allowed ? active.reason : "Passes when rule permits"}
            </p>
          </div>

          {/* Branch B: Blocked -> Breaker Tripped */}
          <div
            className={`rounded-md border p-3 transition-all duration-200 motion-reduce:transition-none ${
              !active.allowed
                ? "border-[#ef4444]/50 bg-[#130a0a]"
                : "border-[#1f1f1f] bg-[#080808] opacity-45"
            }`}
          >
            <div className="flex items-center justify-between gap-2">
              <span className="flex items-center gap-2 font-mono text-[11.5px] font-medium text-[#f2f2f2]">
                <span className="size-1.5 shrink-0 rounded-full bg-[#ef4444]" aria-hidden="true" />
                Blocked → Breaker Tripped
              </span>
              <span className="font-mono text-[10px] uppercase tracking-[0.08em] text-[#ef4444]">
                {!active.allowed ? active.latency : "Standby"}
              </span>
            </div>
            <p className="mt-2 font-mono text-[11px] text-[#a3a3a3]">
              {!active.allowed ? active.reason : "Trips open before execution"}
            </p>
          </div>
        </div>

        {/* Live decision readout strip */}
        <div
          aria-live="polite"
          className="mt-3 flex flex-wrap items-center justify-between gap-2 rounded border border-[#1f1f1f] bg-[#070707] px-3 py-2 font-mono text-[11px]"
        >
          <span className="flex items-center gap-2 text-[#d4d4d4]">
            <span
              className="font-semibold"
              style={{ color: signalColor }}
            >
              {active.allowed ? "ALLOWED" : "BLOCKED"}
            </span>
            <span className="text-[#404040]" aria-hidden="true">·</span>
            <span>{active.tool}</span>
            <span className="text-[#737373]">({active.target})</span>
          </span>
          <span className="text-[#888]">{active.upstreamAction}</span>
        </div>
      </div>
    </div>
  );
}

function QuickstartTerminal() {
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current);
      }
    };
  }, []);

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(quickstartCommands);
      setCopied(true);
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current);
      }
      timerRef.current = window.setTimeout(() => {
        setCopied(false);
      }, 1800);
    } catch {
      setCopied(false);
    }
  };

  return (
    <div className="overflow-hidden rounded-lg border border-[#242424] bg-[#0a0a0a]">
      <div className="flex items-center justify-between border-b border-[#242424] px-4 py-2.5">
        <div className="flex items-center gap-2">
          <span className="size-1.5 rounded-full bg-[#22c55e]" aria-hidden="true" />
          <span className="font-mono text-[11px] uppercase tracking-[0.1em] text-[#737373]">
            sh · quickstart
          </span>
        </div>
        <button
          type="button"
          onClick={handleCopy}
          aria-label={copied ? "Copied commands to clipboard" : "Copy quickstart commands"}
          className={`inline-flex h-7 cursor-pointer items-center gap-1.5 rounded border border-[#262626] bg-[#0d0d0d] px-2.5 font-mono text-[11px] text-[#d4d4d4] hover:border-[#404040] hover:bg-[#141414] hover:text-white ${buttonMotion}`}
        >
          {copied ? (
            <>
              <Check className="size-3 text-[#22c55e]" strokeWidth={2} aria-hidden="true" />
              <span className="text-[#22c55e]">Copied</span>
            </>
          ) : (
            <>
              <Copy className="size-3 text-[#888]" strokeWidth={1.75} aria-hidden="true" />
              <span>Copy</span>
            </>
          )}
        </button>
      </div>
      <pre className="overflow-x-auto px-4 py-4 font-mono text-[12.5px] leading-7 text-[#e5e5e5]">
        <code>
          {quickstartCommands.split("\n").map((line) => (
            <span key={line} className="block whitespace-nowrap">
              <span className="mr-3 select-none text-[#525252]" aria-hidden="true">
                $
              </span>
              {line}
            </span>
          ))}
        </code>
      </pre>
    </div>
  );
}

export function LandingSections() {
  return (
    <>
      {/* Section 1: Workflow */}
      <section
        id="how-it-works"
        aria-labelledby="how-it-works-title"
        className="relative scroll-mt-20 border-t border-[#3c3c3c]"
      >
        <RailJoints />
        <div className="mx-(--side-inset)">
          <div className="px-5 py-12 sm:px-8 sm:py-14 lg:px-10 lg:py-16">
            <p className="font-mono text-[11px] uppercase tracking-[0.14em] text-[#737373]">
              WORKFLOW
            </p>
            <h2
              id="how-it-works-title"
              className="mt-3 max-w-2xl text-2xl font-semibold leading-[1.15] tracking-[-0.03em] text-[#f5f5f5] sm:text-3xl lg:text-[2.125rem]"
            >
              Test every guardrail before an agent hits production.
            </h2>
            <p className="mt-3 max-w-2xl text-[14.5px] leading-relaxed text-[#8a8a8a] sm:text-[15px]">
              Route tool calls through Breaker, test new rules on past runs, require a second operator to sign off, and watch live traffic verify the fix.
            </p>
          </div>

          <div className="grid grid-cols-1 gap-px border-t border-[#242424] bg-[#242424] md:grid-cols-2 lg:grid-cols-4">
            {workflowSteps.map((step) => (
              <div
                key={step.number}
                className="flex flex-col bg-[#070707] p-6 sm:p-7"
              >
                <div className="flex items-center justify-between gap-3">
                  <span className="flex items-center gap-2 font-mono text-xs text-[#737373]">
                    <span
                      className="size-1.5 shrink-0 rounded-full"
                      style={{ backgroundColor: step.dotColor }}
                      aria-hidden="true"
                    />
                    <span>{step.number}</span>
                  </span>
                  <span className="font-mono text-[10px] uppercase tracking-[0.1em] text-[#525252]">
                    {step.tag}
                  </span>
                </div>
                <h3 className="mt-4 text-[17px] font-semibold tracking-[-0.02em] text-[#f2f2f2]">
                  {step.title}
                </h3>
                <p className="mt-2.5 text-[13.5px] leading-relaxed text-[#8a8a8a]">
                  {step.body}
                </p>
              </div>
            ))}
          </div>
        </div>
      </section>

      {/* Section 2: Live Interactive Gateway Flow + Audited Quickstart */}
      <section
        id="architecture"
        aria-labelledby="architecture-title"
        className="relative border-t border-[#3c3c3c]"
      >
        <RailJoints />
        <div className="mx-(--side-inset)">
          <div className="grid grid-cols-1 divide-y divide-[#242424] lg:grid-cols-[1.18fr_1fr] lg:divide-x lg:divide-y-0">
            {/* Left column: Live Interactive Circuit Simulator */}
            <div className="bg-[#070707] px-5 py-12 sm:px-8 sm:py-14 lg:px-10 lg:py-16">
              <p className="font-mono text-[11px] uppercase tracking-[0.14em] text-[#737373]">
                LIVE GATEWAY FLOW
              </p>
              <h2
                id="architecture-title"
                className="mt-3 text-xl font-semibold leading-[1.2] tracking-[-0.025em] text-[#f5f5f5] sm:text-2xl"
              >
                Watch the breaker evaluate every tool call.
              </h2>
              <p className="mt-2.5 max-w-xl text-sm leading-relaxed text-[#8a8a8a]">
                Click any scenario below to trace how Breaker checks Flagsmith policies and trips open before a risky action executes.
              </p>
              <CircuitBreakerSimulator />
            </div>

            {/* Right column: Audited Self-Host Quickstart */}
            <div
              id="quickstart"
              className="flex scroll-mt-20 flex-col gap-6 bg-[#070707] px-5 py-12 sm:px-8 sm:py-14 lg:px-10 lg:py-16"
            >
              <div>
                <p className="font-mono text-[11px] uppercase tracking-[0.14em] text-[#737373]">
                  SELF-HOSTED · OPEN SOURCE
                </p>
                <h2 className="mt-3 text-xl font-semibold leading-[1.2] tracking-[-0.025em] text-[#f5f5f5] sm:text-2xl">
                  Drop in front of your MCP servers.
                </h2>
                <p className="mt-2.5 text-sm leading-relaxed text-[#8a8a8a]">
                  Clone the repo, add your Flagsmith and Gemini keys to{" "}
                  <code className="font-mono text-[12.5px] text-[#d4d4d4]">.env</code>, and boot Postgres plus the gateway on port{" "}
                  <code className="font-mono text-[12.5px] text-[#d4d4d4]">3001</code>.
                </p>
              </div>

              <QuickstartTerminal />

              <ul className="grid grid-cols-1 gap-2.5 border-t border-[#242424] pt-6">
                {capabilities.map(({ icon: Icon, label }) => (
                  <li
                    key={label}
                    className="flex items-center gap-3 text-[13px] text-[#a3a3a3]"
                  >
                    <span className="inline-grid size-7 shrink-0 place-items-center rounded border border-[#242424] bg-[#0d0d0d] text-[#888]">
                      <Icon className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
                    </span>
                    <span className="font-mono text-[12px] tracking-[-0.01em] text-[#d4d4d4]">
                      {label}
                    </span>
                  </li>
                ))}
              </ul>
            </div>
          </div>
        </div>
      </section>

      {/* Section 3: Monochrome Multi-Column Footer */}
      <footer className="relative border-t border-[#3c3c3c] bg-[#070707]">
        <RailJoints />
        <div className="mx-(--side-inset) px-5 sm:px-8 lg:px-10">
          <div className="grid grid-cols-1 gap-10 py-14 md:grid-cols-[1.4fr_repeat(3,minmax(0,1fr))]">
            {/* Left brand column */}
            <div className="max-w-xs">
              <div className="flex items-center gap-2.5">
                <BreakerMark size={24} />
                <span className="text-[15px] font-semibold tracking-[-0.02em] text-[#f5f5f5]">
                  Circuit breakers for AI agents.
                </span>
              </div>
              <p className="mt-3 text-[13px] leading-relaxed text-[#888]">
                Guardrails, dry-run simulation, and instant kill switches powered by Flagsmith.
              </p>
            </div>

            {/* Navigation columns */}
            {footerColumns.map((column) => (
              <div key={column.heading}>
                <p className="font-mono text-[11px] uppercase tracking-[0.12em] text-[#737373]">
                  {column.heading}
                </p>
                <ul className="mt-4 space-y-2.5">
                  {column.links.map((link) => (
                    <li key={link.label}>
                      <a
                        href={link.href}
                        {...(link.external
                          ? { target: "_blank", rel: "noopener noreferrer" }
                          : {})}
                        className="inline-flex items-center gap-2 text-[13px] text-[#a3a3a3] transition-colors duration-150 hover:text-[#f2f2f2] motion-reduce:transition-none"
                      >
                        {"icon" in link && link.icon === "github" && (
                          <svg
                            width="14"
                            height="14"
                            viewBox="0 0 16 16"
                            fill="currentColor"
                            aria-hidden="true"
                            className="shrink-0"
                          >
                            <path d="M8 0C3.58 0 0 3.58 0 8c0 3.54 2.29 6.53 5.47 7.59.4.07.55-.17.55-.38 0-.19-.01-.82-.01-1.49-2.01.37-2.53-.49-2.69-.94-.09-.23-.48-.94-.82-1.13-.28-.15-.68-.52-.01-.53.63-.01 1.08.58 1.23.82.72 1.21 1.87.87 2.33.66.07-.52.28-.87.51-1.07-1.78-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82.64-.18 1.32-.27 2-.27s1.36.09 2 .27c1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.27.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48 0 1.07-.01 1.93-.01 2.2 0 .21.15.46.55.38A8.01 8.01 0 0 0 16 8c0-4.42-3.58-8-8-8Z" />
                          </svg>
                        )}
                        {"icon" in link && link.icon === "gmail" && (
                          <svg
                            width="14"
                            height="14"
                            viewBox="0 0 24 24"
                            fill="none"
                            stroke="currentColor"
                            strokeWidth="1.75"
                            strokeLinecap="round"
                            strokeLinejoin="round"
                            aria-hidden="true"
                            className="shrink-0"
                          >
                            <rect x="2" y="4" width="20" height="16" rx="2" />
                            <path d="m22 7-8.97 5.7a1.94 1.94 0 0 1-2.06 0L2 7" />
                          </svg>
                        )}
                        {link.label}
                      </a>
                    </li>
                  ))}
                </ul>
              </div>
            ))}
          </div>

          <div className="flex flex-wrap items-center justify-between gap-3 border-t border-[#1f1f1f] py-5 text-xs text-[#6b7280]">
            <span>© 2026 Breaker. Open source.</span>
            <span>Built for Toggle Wars · Powered by Flagsmith</span>
          </div>
        </div>
      </footer>
    </>
  );
}
