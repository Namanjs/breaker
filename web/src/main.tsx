import { StrictMode, useEffect, useState, type MouseEventHandler } from "react";
import { createRoot } from "react-dom/client";
import "@fontsource-variable/geist";
import "@fontsource-variable/geist-mono";
import { BreakerMark } from "./components/BreakerMark";
import { DashboardShell } from "./dashboard/DashboardShell";
import { DashboardPreview } from "./landing/DashboardPreview";
import { LandingSections } from "./landing/LandingSections";

function HeroBackdrop() {
  return (
    <svg className="hero-backdrop pointer-events-none z-0 opacity-40 md:opacity-100" aria-hidden="true" fill="none">
      <svg width="40%" height="100%" viewBox="0 0 520 480" preserveAspectRatio="xMinYMid meet">
        <g stroke="#242424">
          <path d="M0 88h106l28 28h124M0 124h72l22 22h182l24 24h106l28 28h42M0 182h100l22-22h122" />
          <path d="M0 312h112l26 26h124l28-28h100l24 24h42M0 357h72l26 26h160M0 407h135l18-18h133" />
          <path d="M96 145v39m76 57v42m90 28v28m-126 18v24m160-215v24" />
          <path d="M54 97v8m-4-4h8m74 106v8m-4-4h8m199 50v8m-4-4h8M58 395v8m-4-4h8m141-33v8m-4-4h8" />
        </g>
        <g stroke="#333333">
          <path d="M0 219h124l22 22h45m31 0h36l16-16h100l18-18h82" />
          <path d="M0 270h81l22 22h60m27 0h48l22-22h132l22 22h44M163 292h27" />
          <path d="M0 336h42l19 19h62m21 0h32l19-19h51M123 355h21" />
        </g>
        <path d="m191 241 24-13" stroke="#4a4a4a" />
        <g fill="#383838">
          <circle cx="222" cy="241" r="2.7" />
          <circle cx="258" cy="116" r="2" />
          <circle cx="244" cy="160" r="2" />
          <circle cx="476" cy="198" r="2.2" />
          <circle cx="456" cy="334" r="2" />
          <circle cx="190" cy="292" r="2.6" />
          <circle cx="262" cy="338" r="2" />
          <circle cx="144" cy="355" r="2.6" />
        </g>
        <g fill="#4a4a4a">
          <rect x="92" y="144" width="4" height="4" />
          <rect x="106" y="310" width="4" height="4" />
          <rect x="256" y="381" width="4" height="4" />
        </g>
        <circle cx="191" cy="241" r="3" fill="#ef4444" />
        <circle cx="163" cy="292" r="3" fill="#22c55e" />
        <circle cx="123" cy="355" r="2.7" fill="#f59e0b" />
      </svg>
      <svg x="60%" width="40%" height="100%" viewBox="0 0 520 480" preserveAspectRatio="xMaxYMid meet">
        <g transform="translate(520 0) scale(-1 1)">
          <g stroke="#242424">
            <path d="M0 77h112l27 27h124M0 121h98l22 22h186M0 163h66l25 25h115l24-24h144l26 26h72" />
            <path d="M0 309h75l31 31h88l22-22h146l28-28h84M0 363h125l22 22h135M0 407h74l22-22h50" />
            <path d="M108 143v30m139-30v22m-100 150v38m78-37v22m-109 36v20" />
            <path d="M68 90v8m-4-4h8m149 112v8m-4-4h8m63 145v8m-4-4h8m-110 37v8m-4-4h8" />
          </g>
          <g stroke="#333333">
            <path d="M0 146h52l22-22h85m27 0h68l23 23h63M159 124h27" />
            <path d="M0 232h117l24 24h54m28 0h41l19-19h111l22 22h62M195 256h28" />
            <path d="M0 279h132l20 20h58l24-24h132l26 26h76" />
          </g>
          <g fill="#383838">
            <circle cx="186" cy="124" r="2.7" />
            <circle cx="263" cy="104" r="2" />
            <circle cx="223" cy="256" r="2.7" />
            <circle cx="210" cy="299" r="2" />
            <circle cx="282" cy="385" r="2" />
            <circle cx="478" cy="259" r="2.2" />
            <circle cx="468" cy="301" r="2" />
          </g>
          <g fill="#4a4a4a">
            <rect x="89" y="186" width="4" height="4" />
            <rect x="104" y="338" width="4" height="4" />
            <rect x="215" y="316" width="4" height="4" />
          </g>
          <circle cx="159" cy="124" r="2.7" fill="#22c55e" />
          <circle cx="195" cy="256" r="3" fill="#38bdf8" />
        </g>
      </svg>
    </svg>
  );
}

const navLinkClass =
  "rounded-md px-3 py-1.5 text-[13px] font-medium transition-colors duration-150 hover:bg-white/[0.04] hover:text-[#f2f2f2] active:bg-white/[0.07] motion-reduce:transition-none";

const buttonMotion =
  "transition-[background-color,border-color,color,scale,transform] duration-150 ease-out active:scale-[0.98] motion-reduce:active:scale-100 motion-reduce:transition-none";

const darkButtonTone =
  "border border-[#262626] bg-[#0d0d0d] text-[#e5e5e5] hover:border-[#404040] hover:bg-[#141414] active:border-[#525252] active:bg-[#0a0a0a]";

function Hero({ onNavigate }: { onNavigate: MouseEventHandler<HTMLAnchorElement> }) {
  return (
    <section className="hero-frame" aria-labelledby="hero-title">
      <HeroBackdrop />
      <div className="hero-content">
        <div className="inline-flex items-center gap-2 rounded-full border border-[#262626] bg-[#0d0d0d] px-3.5 py-1.5 text-xs text-muted sm:text-[13px]">
          <span className="size-1.5 shrink-0 rounded-full bg-[#22c55e]" aria-hidden="true" />
          <span>
            Powered by <span className="font-medium text-[#e5e5e5]">Flagsmith</span> · Open Source
          </span>
        </div>
        <h1 id="hero-title" className="hero-title font-semibold text-[#f5f5f5]">
          <span className="block">Circuit Breakers</span>
          <span className="block">for <span className="hero-highlight">AI Agents.</span></span>
        </h1>
        <p className="max-w-[35rem] text-[15px] leading-relaxed text-[#8a8a8a] sm:text-base">
          Test every guardrail before you flip it. See which agent steps stop, require a second operator to approve, and verify it live.
        </p>
        <div>
          <div className="flex flex-wrap items-center justify-center gap-3">
            <a href="/dashboard" onClick={onNavigate} className={`inline-flex h-10 items-center rounded-lg bg-[#f2f2f2] px-5 text-sm font-medium text-[#070707] hover:bg-white active:bg-[#e5e5e5] ${buttonMotion}`}>
              Launch Dashboard
            </a>
            <a
              href="https://github.com/Namanjs/breaker"
              target="_blank"
              rel="noopener noreferrer"
              className={`inline-flex h-10 items-center gap-2 rounded-lg px-4 text-sm font-medium ${darkButtonTone} ${buttonMotion}`}
            >
              <svg width="16" height="16" viewBox="0 0 16 16" fill="currentColor" aria-hidden="true">
                <path d="M8 0a8 8 0 0 0-2.53 15.59c.4.07.55-.17.55-.38v-1.49c-2.23.49-2.7-.95-2.7-.95-.36-.92-.89-1.16-.89-1.16-.72-.5.06-.49.06-.49.8.06 1.22.82 1.22.82.71 1.22 1.87.87 2.33.66.07-.52.28-.87.51-1.07-1.78-.2-3.65-.89-3.65-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.22 2.2.82a7.67 7.67 0 0 1 4 0c1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.28.82 2.15 0 3.07-1.87 3.75-3.66 3.95.29.25.55.74.55 1.49v2.19c0 .21.14.46.55.38A8 8 0 0 0 8 0Z" />
              </svg>
              View on GitHub
            </a>
          </div>
          <ul className="mt-6 flex flex-wrap items-center justify-center gap-x-5 gap-y-2 font-mono text-xs text-[#737373]">
            <li className="flex items-center gap-2">
              <span className="size-1.5 rounded-full bg-[#22c55e]" aria-hidden="true" />
              Tested
            </li>
            <li className="flex items-center gap-2">
              <span className="size-1.5 rounded-full bg-[#f59e0b]" aria-hidden="true" />
              Guarded
            </li>
            <li className="flex items-center gap-2">
              <span className="size-1.5 rounded-full bg-[#38bdf8]" aria-hidden="true" />
              Switchable
            </li>
          </ul>
        </div>
      </div>
    </section>
  );
}

function LandingPage({ onNavigate }: { onNavigate: MouseEventHandler<HTMLAnchorElement> }) {
  return (
    <div id="home" className="min-h-dvh bg-breaker">
      <header className="relative z-10 flex h-(--topbar-height) items-center justify-between px-(--side-inset) md:grid md:grid-cols-[1fr_auto_1fr]">
        <div className="flex md:justify-self-start">
          <a className="inline-flex items-center gap-2.5 text-[19px] font-bold leading-none tracking-[-0.03em] text-white" href="#home">
            <BreakerMark />
            breaker
          </a>
        </div>
        <nav className="hidden items-center gap-1 md:flex md:justify-self-center" aria-label="Main navigation">
          <a className={`${navLinkClass} text-[#f2f2f2]`} href="#home" aria-current="page">Home</a>
          <a className={`${navLinkClass} text-[#888]`} href="#preview">Preview</a>
          <a className={`${navLinkClass} text-[#888]`} href="#how-it-works">How it works</a>
        </nav>
        <a
          href="https://github.com/Namanjs/breaker#readme"
          target="_blank"
          rel="noopener noreferrer"
          className={`group inline-flex h-9 items-center gap-1.5 rounded-lg px-3.5 text-[13px] font-medium hover:text-white md:justify-self-end ${darkButtonTone} ${buttonMotion}`}
        >
          Docs
          <svg
            aria-hidden="true"
            width="13"
            height="13"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.75"
            strokeLinecap="round"
            strokeLinejoin="round"
            className="text-[#737373] transition-[translate,transform,color] duration-150 ease-out group-hover:text-[#e5e5e5] motion-safe:group-hover:translate-x-0.5 motion-safe:group-hover:-translate-y-0.5 motion-reduce:transition-none motion-reduce:transform-none"
          >
            <path d="M7 17 17 7M7 7h10v10" />
          </svg>
        </a>
      </header>
      <main className="landing-frame">
        <Hero onNavigate={onNavigate} />
        <div id="preview" className="preview-frame scroll-mt-16">
          <div aria-hidden="true" className="pointer-events-none">
            <span className="absolute -top-[2px] left-[calc(var(--side-inset)-2px)] z-30 size-1 bg-[#464646]" />
            <span className="absolute -top-[2px] right-[calc(var(--side-inset)-2px)] z-30 size-1 bg-[#464646]" />
          </div>
          <div className="preview-rails" aria-hidden="true">
            {["left-outer", "left-inner", "right-inner", "right-outer"].map((column) => (
              <span className={`preview-column ${column}`} key={column}>
                <span className="rail-joint rail-joint-upper" />
                <span className="rail-joint rail-joint-lower" />
              </span>
            ))}
          </div>
          <DashboardPreview />
        </div>
        <LandingSections />
      </main>
    </div>
  );
}

function App() {
  const [pathname, setPathname] = useState(() => window.location.pathname);
  const isDashboard = pathname === "/dashboard" || pathname.startsWith("/dashboard/");

  useEffect(() => {
    const syncPath = () => setPathname(window.location.pathname);
    window.addEventListener("popstate", syncPath);
    return () => window.removeEventListener("popstate", syncPath);
  }, []);

  const navigate: MouseEventHandler<HTMLAnchorElement> = (event) => {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey ||
        event.ctrlKey || event.shiftKey || event.altKey) return;

    const destination = event.currentTarget.pathname;
    event.preventDefault();
    if (destination === window.location.pathname && !window.location.hash) return;

    window.history.pushState(null, "", destination);
    setPathname(destination);
    window.scrollTo({ top: 0, behavior: "instant" });
  };

  return isDashboard
    ? <DashboardShell onNavigate={navigate} />
    : <LandingPage onNavigate={navigate} />;
}

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
