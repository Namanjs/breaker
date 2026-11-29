import { useEffect, useRef, useState, type KeyboardEvent } from "react";

type PreviewView = {
  id: "overview" | "draft" | "policies" | "reviews" | "deployments";
  label: string;
  dotColor: string;
  sidebarSrc: string;
  mainSrc: string;
  mainHeight: number;
  alt: string;
};

const previewViews: PreviewView[] = [
  {
    id: "overview",
    label: "Overview",
    dotColor: "#22c55e",
    sidebarSrc: "/preview/overview-sidebar.webp",
    mainSrc: "/preview/overview-main.webp",
    mainHeight: 1209,
    alt: "Breaker Overview dashboard showing 3 agent runs, 3 active Flagsmith policies, 5 blocked calls, a 62% allowed donut breakdown, recent tool call traces, and all recent runs.",
  },
  {
    id: "draft",
    label: "Draft Policy",
    dotColor: "#f59e0b",
    sidebarSrc: "/preview/draft-sidebar.webp",
    mainSrc: "/preview/draft-main.webp",
    mainHeight: 1681,
    alt: "Breaker Draft Policy view showing the Restrict Post Incident Update channels preset with Step 1 Describe, Step 2 Rule, Step 3 Submit, and Simulated Impact across 13 recorded calls.",
  },
  {
    id: "policies",
    label: "Policies",
    dotColor: "#38bdf8",
    sidebarSrc: "/preview/policies-sidebar.webp",
    mainSrc: "/preview/policies-main.webp",
    mainHeight: 2122,
    alt: "Breaker Policies view listing 3 active Policy Rules, 4 switchable Tool Kill Switches, and Segment Overrides synced from Flagsmith.",
  },
  {
    id: "reviews",
    label: "Reviews",
    dotColor: "#f59e0b",
    sidebarSrc: "/preview/reviews-sidebar.webp",
    mainSrc: "/preview/reviews-main.webp",
    mainHeight: 1183,
    alt: "Breaker Reviews view showing the Review Queue, Proposed Flagsmith Changes for Send Confirmation Policy, and Simulated Blast Radius.",
  },
  {
    id: "deployments",
    label: "Deployments",
    dotColor: "#22c55e",
    sidebarSrc: "/preview/deployments-sidebar.webp",
    mainSrc: "/preview/deployments-main.webp",
    mainHeight: 2002,
    alt: "Breaker Deployments view showing the Deployments list, verified Deployment #4, Post-Deploy Verification, Observed Live Evidence, and Deployed Change Before/After.",
  },
];

// Exact percentage coordinates of the 5 sidebar nav buttons inside the 312x1132 (1.5x) sidebar slice
const SIDEBAR_LEFT = "4.84%";
const SIDEBAR_WIDTH = "89.92%";
const SIDEBAR_TOP_START = 8.44;
const SIDEBAR_ROW_STRIDE = 5.11;
const SIDEBAR_ROW_HEIGHT = "4.67%";

export function DashboardPreview() {
  const [activeId, setActiveId] = useState<PreviewView["id"]>("overview");
  const tabRefs = useRef<Array<HTMLButtonElement | null>>([]);
  const mainPaneRef = useRef<HTMLDivElement | null>(null);

  const activeIndex = previewViews.findIndex((view) => view.id === activeId);
  const activeView = previewViews[activeIndex] ?? previewViews[0];

  useEffect(() => {
    if (mainPaneRef.current) {
      mainPaneRef.current.scrollTop = 0;
    }
  }, [activeId]);

  // Lazily preload inactive preview views after mount so tab switching is instant without stacked DOM layers
  useEffect(() => {
    const preloaded: HTMLImageElement[] = [];
    const preload = () => {
      for (const view of previewViews) {
        if (view.id === "overview") continue;
        for (const src of [view.sidebarSrc, view.mainSrc]) {
          const img = new Image();
          img.decoding = "async";
          img.src = src;
          preloaded.push(img);
        }
      }
    };

    const win = window as Window & {
      requestIdleCallback?: (cb: () => void, opts?: { timeout: number }) => number;
      cancelIdleCallback?: (id: number) => void;
    };

    if (typeof win.requestIdleCallback === "function") {
      const idleId = win.requestIdleCallback(preload, { timeout: 1200 });
      return () => {
        win.cancelIdleCallback?.(idleId);
        preloaded.length = 0;
      };
    }

    const timerId = window.setTimeout(preload, 200);
    return () => {
      window.clearTimeout(timerId);
      preloaded.length = 0;
    };
  }, []);

  function handleTabKeyDown(event: KeyboardEvent<HTMLButtonElement>, index: number) {
    let nextIndex: number | null = null;
    if (event.key === "ArrowDown" || event.key === "ArrowRight") {
      nextIndex = (index + 1) % previewViews.length;
    } else if (event.key === "ArrowUp" || event.key === "ArrowLeft") {
      nextIndex = (index - 1 + previewViews.length) % previewViews.length;
    } else if (event.key === "Home") {
      nextIndex = 0;
    } else if (event.key === "End") {
      nextIndex = previewViews.length - 1;
    }

    if (nextIndex === null) return;
    event.preventDefault();
    const target = previewViews[nextIndex];
    setActiveId(target.id);
    tabRefs.current[nextIndex]?.focus();
  }

  return (
    <div className="relative z-10 mx-(--side-inset) pt-[calc(var(--inner-rail-offset)+1px)] pb-[26px] lg:mx-[calc(11.9%+1px)]">
      <div className="overflow-hidden border border-[#262626] bg-[#070707] lg:border-0">
        {/* Mobile-only compact horizontal view switcher above the scrollable main image */}
        <div className="flex items-center gap-1 overflow-x-auto border-b border-[#1f1f1f] bg-[#0a0a0a] px-3 py-2 sm:hidden">
          {previewViews.map((view) => {
            const isActive = view.id === activeView.id;
            return (
              <button
                key={view.id}
                type="button"
                aria-pressed={isActive}
                onClick={() => setActiveId(view.id)}
                className={`inline-flex shrink-0 items-center gap-1.5 rounded-md border px-2.5 py-1 text-xs font-medium whitespace-nowrap transition-colors ${
                  isActive
                    ? "border-[#303030] bg-[#141414] text-[#f5f5f5]"
                    : "border-transparent text-[#888] hover:text-[#e5e5e5]"
                }`}
              >
                <span className="size-1.5 rounded-full" style={{ backgroundColor: view.dotColor }} aria-hidden="true" />
                {view.label}
              </button>
            );
          })}
        </div>

        {/* Interactive frozen dashboard stage: pinned clickable sidebar + vertically scrollable main pane */}
        <div className="preview-stage aspect-[16/10] w-full overflow-hidden bg-[#070707] sm:grid sm:grid-cols-[17.22%_1fr]">
          {/* Pinned left sidebar with 1:1 interactive tab hotspots */}
          <div className="relative hidden h-full overflow-hidden border-r border-[#242424] bg-[#070707] sm:block">
            <img
              key={activeView.id}
              src={activeView.sidebarSrc}
              alt=""
              aria-hidden="true"
              width={312}
              height={1132}
              loading="eager"
              decoding="async"
              className="block h-full w-full bg-[#070707] object-cover object-top"
            />

            <div
              role="tablist"
              aria-label="Preview Breaker dashboard views"
              aria-orientation="vertical"
              className="absolute inset-0"
            >
              {previewViews.map((view, index) => {
                const isActive = view.id === activeView.id;
                return (
                  <button
                    key={view.id}
                    ref={(node) => {
                      tabRefs.current[index] = node;
                    }}
                    id={`preview-sidebar-${view.id}`}
                    type="button"
                    role="tab"
                    aria-selected={isActive}
                    aria-controls={`preview-panel-${view.id}`}
                    aria-label={`Preview ${view.label}`}
                    tabIndex={isActive ? 0 : -1}
                    onClick={() => setActiveId(view.id)}
                    onKeyDown={(event) => handleTabKeyDown(event, index)}
                    style={{
                      left: SIDEBAR_LEFT,
                      width: SIDEBAR_WIDTH,
                      top: `${(SIDEBAR_TOP_START + index * SIDEBAR_ROW_STRIDE).toFixed(2)}%`,
                      height: SIDEBAR_ROW_HEIGHT,
                    }}
                    className={`absolute z-10 cursor-pointer rounded-lg border border-transparent bg-transparent transition-colors duration-150 focus-visible:outline-1 focus-visible:outline-[#ddd] focus-visible:outline-offset-2 motion-reduce:transition-none ${
                      isActive
                        ? ""
                        : "hover:border-white/[0.14] hover:bg-white/[0.05]"
                    }`}
                  />
                );
              })}
            </div>
          </div>

          {/* Non-scrolling outer wrapper so the bottom fade overlay stays static instead of sticky-repainting */}
          <div className="relative h-full min-h-0 overflow-hidden bg-[#070707]">
            {/* Vertically scrollable frozen main pane */}
            <div
              ref={mainPaneRef}
              id={`preview-panel-${activeView.id}`}
              role="tabpanel"
              aria-labelledby={`preview-sidebar-${activeView.id}`}
              tabIndex={0}
              className="preview-main-pane relative h-full overflow-y-auto overscroll-contain bg-[#070707] focus-visible:outline-1 focus-visible:outline-[#404040] focus-visible:-outline-offset-1"
            >
              <img
                key={activeView.id}
                src={activeView.mainSrc}
                alt={activeView.alt}
                width={1500}
                height={activeView.mainHeight}
                loading="eager"
                decoding="async"
                className="block h-auto w-full bg-[#070707]"
              />
            </div>
            <div
              aria-hidden="true"
              className="pointer-events-none absolute inset-x-0 bottom-0 h-8 bg-gradient-to-t from-[#070707]/80 to-transparent"
            />
          </div>
        </div>
      </div>
    </div>
  );
}
