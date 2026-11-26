# Breaker Design System

> **Breaker is an electrical circuit breaker for AI tool calls, and Flagsmith is the switch.**

Breaker's console (`web/`) and public landing page (`site/`) share a single quiet visual language built for fast scanning under pressure.

## Core principle: colour means state

Most of the interface stays graphite and off-white. Saturated colour appears **only** to communicate runtime state, always paired with a dot or icon and a word — never colour alone:

| State | Token | Hex | Background tint | Meaning |
| --- | --- | --- | --- | --- |
| Allow / Flow | `--allow` | `#3DD68C` | `rgb(61 214 140 / 0.10)` | Allowed call, active tool, passing check, synced connection |
| Block / Trip | `--block` | `#FF5C61` | `rgb(255 92 97 / 0.10)` | Blocked call, tripped kill switch, unguarded risk, error |
| Hold / Escalate | `--hold` | `#F5B547` | `rgb(245 181 71 / 0.10)` | Held for human review, escalated run, paused batch, routine friction |
| Muted / Standby | `--muted-state` | `#7C838D` | `rgb(124 131 141 / 0.12)` | Cancelled follow-up, standby, off-by-design rollout (`20% rollout`) |

Primary action buttons use `--primary` (`#ECEDEE`) with `--primary-fg` (`#0B0C0E`) — never saturated colour. No gradients, no glow halos, and no coloured left-border stripes thicker than 1px.

## Surface & neutral tokens

```css
:root {
  color-scheme: dark;
  --bg:          #0B0C0E;  /* canvas */
  --panel:       #111317;  /* single-level panel */
  --raised:      #171A1F;  /* hover rows, inputs, active tab, menus */
  --line:        #23272E;  /* 1px hairline dividers + panel borders */
  --line-strong: #323840;  /* secondary button & input borders */
  --text:        #ECEDEE;  /* primary text */
  --text-2:      #A3A9B2;  /* secondary text */
  --text-3:      #7C838D;  /* meta / timestamps (≥ 4.5:1 on --bg and --panel) */
  --focus:       #9DB8FF;  /* 2px keyboard focus ring */
}
```

Browser surfaces are themed from the same tokens: text selection (`--text` on `#3A4250`), caret (`--text`), scrollbars (`--line-strong` on `--bg`), and keyboard focus rings (`2px solid var(--focus)`, `2px` offset).

## Typography

- **Geist Variable** (`@fontsource-variable/geist`) for all UI labels, headings, and prose.
- **Geist Mono Variable** (`@fontsource-variable/geist-mono`) strictly for identifiers (`REC-1001`, `finance-bot`), dollar amounts, Flagsmith flag/segment names, timestamps, and code blocks.
- `font-variant-numeric: tabular-nums` is enabled on all tables, stats, timestamps, and monetary values.

### Console scale (fixed `px`/`rem`, no fluid sizing)

| Role | Size / Line-height | Weight | Tracking |
| --- | --- | --- | --- |
| `meta` | 12px / 16px | 500 | `0` |
| `body-sm` | 13px / 20px | 400 | `0` |
| `body` | 14px / 22px | 400 | `0` |
| `title` | 16px / 24px | 600 | `-0.01em` |
| `page` | 20px / 28px | 600 | `-0.02em` |
| `stat` | 28px / 32px | 600 | `-0.02em` |

Landing page prose uses `17px / 28px` (65–72ch max measure), with display hero type at `clamp(40px, 6vw, 72px)` (`-0.03em`). No uppercase eyebrow/kicker labels above headings and no decorative `01 / 02 / 03` section numbers.

## Layout & component discipline

- **Single level of container:** panels sit on `--bg` with a `1px solid var(--line)` border, `10px` radius, and no shadow. Inside a panel, separate rows and sections with `1px` hairlines — never nested bordered boxes.
- **Menus and popovers** use elevation (`0 8px 24px rgb(0 0 0 / 0.4)`) with no border.
- **One primary button per view:** when a stronger action appears (such as **Approve & Push to Flagsmith** or **Promote Winner**), secondary triggers step down to `.btn-secondary`.
- **At most one status chip per row:** chips are `20px` tall pills with a `6px` dot and label. Auxiliary metadata (`agent · record · tier · env · time`) renders as a plain `.meta-line` joined with `·`.
- **Icons:** Lucide icons (`16px`, `1.5` stroke) or authored geometric SVG; no emoji or unicode arrows standing in for icons.
- **Motion:** UI transitions run at `160ms cubic-bezier(0.2, 0.8, 0.2, 1)`. The circuit breaker diagram (`Agent → Breaker → Flagsmith → Tools`) is the sole choreographed motion, with `prefers-reduced-motion` falling back to clear static end states.
