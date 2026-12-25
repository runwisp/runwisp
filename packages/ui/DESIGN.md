<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# RunWisp UI — Design Contract ("Runbook" aesthetic)

This is the single reference for restyling `@runwisp/ui` components. The look is an
**operator's terminal / runbook**: monospace chrome, hairline rules, small radii, borderless
cards lifted off the page by a faint shadow. It comes from the redesigned website. Every component must follow these rules so
the library reads as one system.

## Hard constraints (do not break these)

1. **Props are a published API.** Three apps consume this package (see [Consumers](#consumers)).
   Add props freely; renaming or removing a prop, variant, or snippet breaks someone's build,
   so do it only when no consumer uses it.
2. **No hardcoded colors.** Reference the semantic tokens (`bg-surface`, `text-on-surface`,
   `border-outline`, `text-primary`, `bg-primary`, the `-soft`/`-soft-text`/`-soft-border`
   sets) or the `--rw-*` custom properties. The palette lives in `theme-tokens.css`,
   `theme-palettes.css` + `theme.css` — never inline a hex.
3. **The log console follows the theme; terminal and code surfaces stay dark.** `LogConsole`
   and its chrome use the `--rw-con-*` / `--rw-ansi-*` palettes, which flip with light/dark.
   Code blocks and website "device" surfaces use the fixed `--rw-term-*` / `--rw-syn-*`
   palettes and must NOT flip.

## Text contrast

`on-surface-muted` is 6:1 or better and `on-surface-faint` 4.5:1 or better on every
surface of every theme; `theme-contrast.test.ts` checks it. Faint is the quietest text there
is, so never dim it (or muted) further with `opacity-*` or a `/60` modifier.

## Typography

- **Body / sans:** `font-sans` = TASA Orbiter. Used only for prose/body copy.
- **Headings + all chrome:** `font-mono` = Geist Mono (variable, 100–900). Headings, labels,
  nav, buttons, badges, table headers, code — all mono.
- **Headings (`h1`–`h3` and `Heading`):** `font-mono`, weight **800**, line-height 1.1,
  letter-spacing `-0.02em`, `text-wrap: balance`. `theme.css` applies this to raw `h1`–`h3`;
  `Heading` opts out of that rule and carries the same look in its own classes, so reach for
  `Heading` when a title needs a size other than its level's default.
- **Eyebrow / kicker:** mono, ~11.5px, weight 500, letter-spacing `0.16em`, `uppercase`,
  color = `text-info` / teal-bright (`--rw-info` bright variant). This is the tab/label voice.
- **Brand lockup** (the mark + `RunWisp` wordmark): the one deliberate exception — wordmark is
  `font-sans` weight 700, `-0.02em`, 20px beside a 30px mark (`Logo size="md"`), 8px gap. App
  chrome uses the burning flame (`animated`), which falls back to the flat mark under
  reduced motion. Brand voice, not chrome.

### Mono vs sans — the deciding rule

The two fonts split by _what the text is_, never by where it sits. The same value must never
render mono in one panel and sans in another (a task name mono in the sidebar but sans in a
card is the exact bug this rule exists to prevent).

**Mono** — anything the operator could type, grep, or paste. It is a token, not a sentence:

- task names, run IDs, ULIDs, fingerprints, hostnames, PIDs
- cron expressions, durations (`15s`, `167ms`), timestamps, exit codes
- file paths, shell commands, env var names, config keys, TOML values, URLs
- counts and numeric stats (`14/14`, `100%`), version strings
- all chrome: nav items, buttons, tabs, badges, table headers, section headings, eyebrows,
  status labels, keyboard hints

**Sans** — anything written for a human to read as prose:

- descriptions, empty-state sentences ("Nothing waiting for triage")
- relative time phrases ("2 minutes ago", "in 4 minutes")
- helper/hint text under form fields, error messages, tooltips, docs copy

When a line mixes both, mark up only the token: `<span class="font-mono">healthcheck-api</span>
failed 3 times`. Do not set the whole line mono to avoid a nested span.

## Radii (small — this is signature)

- **Everything square-ish is 3px** (`rounded-[3px]`): controls (buttons, inputs, tabs, chips,
  small pills) and panels, cards, code boxes, popovers and modals alike. One radius, so a card
  and the control inside it share a corner.
- **macOS-window shell** (if used): 11px.
- **Round pills / avatars / status dots**: `rounded-full`.
- **Toggles are 3px too**: a key in a slot. Off, a sunken grey track with a raised white key;
  on, a `bevel-primary bevel-stronger` track with a solid `bg-primary keycap` key. The key slides.
- Do not use the old `rounded-lg`/`rounded-xl` (8–12px) look anywhere.

## Borders & elevation

- **Cards have no border; everything inside them is hairlines.** Controls, dividers and
  tables use the hairline `border-outline`. A card (`Card`, the shell's cards below, the
  sidebar footer cards) has no border:
  `shadow-card` (`--rw-shadow-card`) lifts it off the page tone: in light mode a short, faint
  shadow close under it, in dark mode a faint top highlight over a deep, soft shadow.
- **A card's shadow never falls on another card, and is never cut off.** Where cards sit
  side by side (the app shell, the run rail and detail panel, the overview grid), each casts
  its drop with `lift` (theme.css): the drop paints on a `::before` in the app root's bottom
  layer, under every card, and the card's own `shadow-card` keeps only the edge. `lift` needs
  a positioned element that doesn't clip or start a stacking context, so a card that does
  (`overflow-hidden`, `frost`, a z-index) sits in a lifted wrapper. Two cards joined into one
  (the page header and the task strip) cast one drop: the strip's caster reaches up behind the
  header (`--rw-lift-top`). Nothing between a card and the window edge clips: the page
  scroller runs to the window edge and 2rem under the sidebar, and a scroller inside a card
  reaches past its rows by their shadow. Menus, popovers, tooltips and toasts
  keep their hairline edge: they float over anything, and the edge is what separates them.
  The frost bars floating over a list or log inside a card (run header, run list toolbar,
  console status line, find bar) have no border either: `shadow-float`
  (`--rw-shadow-float`) is a soft halo with little offset, so it rings the bar on the card's
  own white instead of pooling under it like the card shadow does. It reaches 8px,
  the bars' inset, so the card's edge never cuts it.
  The page header takes it too once the page scrolls under it, since its lift is cast
  under the scroller and the cards scrolling past cover it.
- **App shell is the exception.** No hairlines between sidebar, header and content: the page
  is cards on the page tone (`bg-surface-sunken`). The sidebar sits on the page; from `lg` up
  the header is a `frost frost-raised` card (3px radius) 8px in from the window edges. On a
  task page the task strip joins the header into one card, and below it the run rail and the
  detail panel are two more cards side by side, 8px apart (3px radius, each in a `lift` wrapper);
  All Runs uses the same pair. The detail card shows the run's outcome as a soft glow of the
  status colour leaking out of its left edge into the gap (no solid stripe), passing under the
  rail card rather than over it. It breathes
  while the run is live; its rule owns `box-shadow`, so it appends the card's edge
  (`var(--tw-shadow)`). The
  sidebar's brand is a `frost frost-sidebar` card level with the page header, and its footer is cards
  inset 8px from the edges, like the page cards (feedback card, then the connection status as a `frost frost-sidebar` card; when the connection is down it
  keeps that glass, washed in warning or danger with `--rw-frost-wash`, never a see-through bevel
  the nav would show through).
  Both are sticky inside the nav scroller, so the nav scrolls under them; their drops are cast
  by the opaque backings outside the scroller, which would clip them. The nav and page
  scrollers run to the window edges; the cards keep their 8px inset as padding.
  The page header floats over the page scroller so the page scrolls up under it, and so do the
  banners below it (`frost frost-raised`, washed in warning when the config is stale); on a task
  page the task strip is `frost` on an opaque card fill (nothing scrolls under it), so the two
  read as one card. The
  run list's toolbar and filter chips are one `frost` bar floating over the list the same way.
- **The run console has no toolbar of its own.** It starts right under the run header, and its
  view toggles (wrap, expand) sit there as ghost icon buttons beside the run's actions; find,
  download and delete fold into the ⋯ menu. Only the maximized console gets a toolbar, since
  the run header isn't on screen then: a 52px `frost` card floating 8px in over the log, like
  the run header, with the run's dot, task name and status on the left and the run header's
  icon buttons (find, wrap, restore) on the right, same size, no labels. The log scrolls up
  under it. The maximized console is a hairline-bordered card with the light-only shadow. Its status line (stream state, line count, follow)
  is a frosted card floating over the bottom of the log, in the console palette, and
  "Scroll to bottom" lives in that card's right end instead of floating on its own. The find
  bar is the same card at the top right; its field is a soft well with no ring (the caret
  is the focus cue) that tints red when nothing matches. Both use `frost`, and their buttons use
  `console-button` (lit: `console-button-on`), the console-palette twin of the icon button.
- **Dark mode = no drop shadows, except the card lift and the status light.** The
  `shadow-xs`…`shadow-xl` scale resolves to `none` in dark; `shadow-card` is the one that
  stays. Don't reach for a raw shadow to lift something in dark.
- **Light mode = restrained elevation.** Panels/cards: `0 1px 2px rgba(16,41,43,.04),
0 12px 28px -20px rgba(16,41,43,.22)`. Terminal-surfaced things get a slightly deeper drop.
  Prefer the existing `--shadow-sm/md` tokens (retuned in Phase 1) over inline shadows.

## Interaction

- **Focus ring:** `2px solid` teal-bright (`--rw-ring`), offset 2px. Keep it crisp — no big
  soft glow rings.
- **Checkboxes** outline an empty box in `on-surface-faint`: the hairline `outline` disappears on
  a dark card, and an empty box has nothing else to show.
- **Hover:** lift toward teal — border goes `border-outline-hover`, text/icon can go
  `text-primary`; ghost surfaces get `bg-surface-sunken`.
- **Cursor:** anything clickable shows the hand. The base layer sets `cursor: pointer` on
  enabled buttons and `role="button"`, so a clickable `<div>` needs `cursor-pointer` itself.
- **Active (buttons):** `active:translate-y-[1px]` (the physical key-press feel). Keep the
  existing `active:` color darkening.

### Motion — instant by default

A transition is a cost paid on every interaction, so it has to buy something. **Hover, focus,
active and state changes are instant.** Do not add `transition-colors`, `transition-all`,
`transition-shadow` or `transition-opacity` to anything; a hover that fades in over 150ms is
a hover that feels 150ms late. Menus, popovers, dropdowns and inline error messages appear
instantly too — no scale-in, no fade-in.

Motion is only correct when the movement itself is the information:

- **Something is working** — spinners, skeleton pulse, the live/running dot pulse.
- **Something moved in space** — a drawer or sheet sliding from an edge, so you know where it
  came from and where it went.
- **A value changed continuously** — a progress bar's width, an accordion's height.
- **A full-viewport surface appeared** — a backdrop fade, so the page doesn't flash.

Everything else is decoration. When motion is warranted, keep it ≤150ms and set the timing
inline — there is no duration scale to reach for.

- Respect `prefers-reduced-motion` — no essential motion.

## Buttons (`button-styles.ts`)

- Mono, ~13.5px, weight 500, padding ≈ `0.72em 1.15em`, radius **3px**.
- **Every button is a soft bevel, never a solid fill.** `primary` is `bevel-primary
bevel-strong` with `text-primary` and semibold text: the same glass as the secondary
  buttons beside it, with twice the tint so it still reads first. Hover deepens it
  (`hover:bevel-stronger`). `danger` / `success` are the same with their `-soft-text` tone.
  `keycap` stays in `theme.css` for anything that really is a solid fill, but no button
  variant uses it.
- `secondary`: the neutral bevel (`bevel-neutral`, `border-transparent`), hover
  `bevel-primary` + `text-primary`. `ghost` is flat until hovered, then `bevel-neutral`.
- **Toolbar icon buttons** (sort, filter, fold, wrap, maximize, ⋯) share `ICON_BUTTON`
  from `button-styles.ts`: flat and muted, `bevel-neutral` on hover, a 1px press, and
  `ICON_BUTTON_ON` (`bevel-primary text-primary`) while their menu is open or their
  setting is on. Neighbours in one toolbar must be the same box (`h-7 min-w-7` in the run
  list header), so hover and click never look different from one icon to the next.
- Hand-rolled buttons follow the same split: a tinted action (Run again, Stop) is a
  `bevel-<tone>` with the tone's text colour, a plain one (Download, Load more) is the neutral
  bevel. No `border-*-soft-border` outlines on buttons.
- Sizes keep the existing `xs|sm|md|lg` enum — only adjust the class strings, not the names.

## Dialogs, drawers, menus

- A modal or drawer is a pane of glass (`glass`): 3px radius, the same edges as the bevel (white
  top edge, grey bottom edge, only a whisper of a ring at the sides, no hairline border) over the
  card surface at half (`--rw-glass-tint`, tuned apart from the `frost-raised` chrome) on its own blur (`--rw-glass-blur`), with a faint sheen and a `shadow-lg` lift in light
  mode. No hairline
  under its title and no grey footer band; header, body and footer are spaced, not ruled.
  The close ✕ is a toolbar icon button.
- Every scrim (behind a modal, a drawer, the maximized console, the mobile sidebar) is
  `scrim`: one dim (`--rw-backdrop`), one 11px blur (`--rw-scrim-blur`).
- A drawer floats 8px in from the window edges like the shell's cards instead of running
  flush to them.
- Menus, popovers and toasts are `frost`, so what's under them blurs instead of showing through.
  `frost` is the one frosted glass for anything that floats over content: a 1-bit grain tile
  (mostly light specks in light mode, so the glass reads frosted without greying white cards;
  mostly dark specks in dark) over the log console's background (`--rw-con-bg`: white at 70% in light
  mode, the card colour at 66% in dark), on a blur saturated 1.6× (`--rw-frost-blur`; header glass, dialogs and scrims
  each have their own radius, the sidebar cards the lightest) and a hairline edge. Its
  values are the `--rw-frost-*` tokens. It colours the edge only; add `border` (or `border-t`
  for a surface flush with its container) for the hairline on menus and popovers; the frost
  bars inside cards take `shadow-float` instead.
  `frost-raised` swaps the tint for the card surface at 83% (`--rw-frost-raised-tint`, on
  `--rw-frost-raised-blur`), for frosted chrome that has to
  read as a white card (the page header, the task strip joined to it, and the sidebar's brand
  and connection cards), so every card in the shell is one tone. AppLayout puts an opaque
  card-coloured backing under the scrollers where that chrome sits, so at rest it is a plain
  card and only what scrolls in over the backing shows, blurred. The swap (and `--rw-frost-wash`)
  doesn't inherit, so a menu or tooltip opened inside that chrome keeps the plain frost.
  `frost-sidebar` is the same tint on its own blur (`--rw-frost-sidebar-blur`) for the sidebar's
  brand and connection cards.

## Badges / pills / chips

- Mono, small, **3px** radius, like every other control.
- **Status badges are a soft bevel, not an outline.** Use the `bevel-<colour>` utility
  (`theme.css`) with the matching text colour: `text-success-soft-text bevel-success-soft-text`,
  neutral states `text-on-surface-muted bevel-neutral`. No `border`, no `bg-*`; the utility
  draws a faint tint under glass, and in both themes it reads as a pane of glass, not an
  outline. Light mode is embossed: tint plus a faint white sheen fading top to bottom, a
  white top edge over a soft grey inset, a toned bottom edge under a soft white inset (each
  inset makes its edge stand out, even on a white card), only a whisper of a ring at the sides,
  and a soft lift of the tone below. Dark mode: flat see-through tint, light top edge, toned
  bottom edge. Keep the light sheen and insets faint and never add a hard or wide drop shadow or
  a full-strength ring; the first reads as 2007 gloss, the second as an outline button.
- **Grey is `bevel-neutral`, never `bevel-on-surface-<x>`.** A grey tint has no hue to carry
  the toned edges, so in light mode it would be all edge. `bevel-neutral` is the same glass over a
  lighter (2%) grey tint.
- **Tags** (task groups like Health, Services: the default `Badge`) are the neutral bevel:
  `text-on-surface-muted bevel-neutral`. `outline` badges (task source, compose) stay
  a plain hairline `border`.
- Don't add a coloured `border` to a badge; that is the look the bevel replaced.
- **Selected / active is a `bevel-primary`.** The same treatment marks "this one": the active
  nav item, the selected run row, the active filter tab, applied filter chips, link chips and
  the picked option of a chart's `ChoiceGroup` (time range, scale).
  Drop the element's border colour (`border-transparent`) rather than stacking one on top.
  On a white card (run history) add `bevel-emboss`: a soft grey haze above the white top edge,
  which otherwise vanishes on white. Keep it blurred; a crisp line reads as a border.
  The bevel is the whole cue: no status-coloured bar beside the selected row. A run that
  arrives live drops into the list wearing the same primary bevel, which fades back into the
  list over a second and a half (`.run-arrive`).
- **List entries and hover are bevels too.** A clickable entry (overview task rows,
  `TaskCard`) is a `bevel-neutral` that lifts to `hover:bevel-primary`; a row that only
  highlights on hover (sidebar nav, recent activity) gets `hover:bevel-neutral`. An entry that
  is an alarm (needs attention) is a `bevel-danger-soft-text`. No coloured left keyline
  (`border-l-4 border-l-<tone>`): state lives in the entry's dot or badge.

## Terminal / code surfaces

- Log console: background `--rw-con-bg`, chrome `--rw-con-panel`, text `--rw-con-text`,
  dim/gutter `--rw-con-dim` / `--rw-con-gutter`, hairlines `--rw-con-line`, state colours
  `--rw-con-accent` / `-ok` / `-warn` / `-bad`. All of them flip with the theme, and the
  surfaces and text map to the semantic tokens in both themes, so in dark mode the console
  is the same teal card as the panes beside it, not a separate blue-grey.
- Code blocks and website terminals: background `--rw-term` (fixed dark).
- Syntax tokens: comment `--rw-syn-comment`, keyword `--rw-syn-kw`, string `--rw-syn-str`,
  number `--rw-syn-num`, punctuation `--rw-syn-punc`, function `--rw-syn-fn`.
- These are added to `theme-tokens.css` in Phase 1. Use them; do not invent new ones.

## Layout voice

- **Edges line up.** Shell cards (sidebar brand, header, sidebar footer) sit 8px apart and
  8px from the window. Page content is inset 24px from the header card on both sides; the
  right inset counts the scrollbar (measured, since overlay scrollbars take no room), so
  it matches the left. A card floating over a list (the run list toolbar) ends where the
  list's rows end for the same reason.
  Sidebar links, the brand and the footer share one 8px inset, so their icons share a left
  edge. Cards in a row are 20px apart, start their content 24px from the top so titles in a
  row share a baseline, and a narrow card may keep 16px sides. Hover rows inside a card pull
  out by their own padding (`-mx-2.5 p-2.5`) so their content aligns with the card title.
  Text sizes without a matching Tailwind line height (`text-[13px]`) get one (`leading-5`):
  a 19.5px line puts everything under it on half pixels and blurs card edges.
- Section labels sit on a hairline as an uppercase mono "tab" (the eyebrow style above).
- **Pane tab / pane tag** (the website's `.pane-tab` / `.pane-tag`): a panel's title can ride
  its own top border — absolutely positioned, `-translate-y-1/2`, `bg-surface-sunken px-2` to
  knock out the line, mono ~10.5px, **lowercase**, tracked `0.06em`. A short state token may
  ride the same line on the right, colored by the `-soft-text` tokens. Lowercase is what
  separates a pane title from an eyebrow; don't mix the two voices on one element.
- **Tint is for alarms only.** Stats sit in one readout panel: a single bordered panel split
  into cells by hairlines (`gap-px` over `bg-outline`), each titled by a lowercase mono label.
  A number stays neutral while things are fine and takes a tone only when they aren't, so a
  failure is the one lit thing on the page.
- **Charts show what a number is made of.** A chart lives in an ordinary titled card and
  leads with its headline number (large mono, the unit small and muted beside it), with the
  legend under it doubling as the readout. Time goes in a stacked bar chart: one bar per
  hour with a 3px rounded top, failures on the baseline, segments flush with no gap between them, dashed
  hairline gridlines at half and at a round top value labelled on the right, mono hour
  marks below. Pointing at a bar dims the rest and the headline reads that bar. A ratio
  (healthy tasks, success rate) is a small ring with round-capped slices, set beside its
  number and a short label. A live reading over time (CPU, memory) is a `Sparkline` on the
  same unframed plot: dashed hairlines at the top and half, a solid baseline, a 1.5px line
  over an area that fades out toward the baseline, and a dot on the newest value. It only
  draws samples it has, so a short history starts part way across instead of a flat zero; given
  their times, it places each sample at its time and breaks the line where samples are missing. The
  history of one thing (a run's CPU and memory) is a `UsageChart`: the same plot with a round top
  value labelled on the right and start and end times below, one plot per measure, never two
  scales on one. The line breaks where nothing was measured, the peak is always written out, and
  pointing at a moment (or the arrow keys) moves one crosshair through every plot while the
  headlines read it. What a whole is made of over time (the machine's CPU and memory by
  task) is a `StackedUsageChart`: the same plot with one flush band per part, bottom up, and
  the whole as a 1.5px `on-surface-muted` line above them, so the space in between is the
  rest. Parts are told apart by the categorical tokens `chart-1` to `chart-6`, handed out in a
  fixed order (never by rank, never reused for a status); anything past six folds into one
  `chart-other` band, and a second grey part is hatched. A table under it names every part
  and reads the moment pointed at, so no value lives only in a colour.
  Fills use the chart tokens (`chart-good`, `chart-bad`,
  `chart-other`): primary teal as is, the danger red with its chroma cut (same lightness, not
  washed toward white) and a quiet grey, so failures are still the one red thing without
  shouting. A number turns `danger-soft-text` only when it isn't all good.
- **No framed icon badges.** A big mono number in a tab-titled pane says "operator console";
  a soft-tinted rounded square holding a lucide glyph says "dashboard template". If a stat
  needs an icon to be legible, the label is wrong.
- ASCII affordances are welcome where they already fit the component (`❯`, `$`, `──`,
  `[copy]` bracket buttons) but don't force them into generic primitives.

## When in doubt

The tokens in `theme-tokens.css` are the canonical palette for every RunWisp surface
(dashboard, Station, docs, runwisp.com). For composition, runwisp.com's
`src/styles/app.css` (`.btn`, `.pane`, `.nav`, `.eyebrow`, `.codebox`) is the reference.
Express it through the semantic tokens above, never by copying raw hex into a component.

## Consumers

Three apps ship this package: the **daemon web UI** (`apps/ui`, workspace dependency),
**Station** (pins a published version from npm) and **runwisp.com** (published version, Astro).
A component nobody in this repo imports is not dead code: one of the other two may use it, or
should. Never delete a component because this repo doesn't import it. When an app hand-rolls
something a component here almost covers, extend the component and adopt it instead.

- **Import from the barrel** (`import { Button } from "@runwisp/ui"`). Deep
  `@runwisp/ui/components/*` imports are rejected by `@runwisp/eslint-config/svelte`.
- **No colours of your own.** An app stylesheet maps or composes `--rw-*` tokens
  (`color-mix()` for tints); it never redefines them or adds hex. The exceptions are
  places that need literal values (email templates, Satori OG images, Expressive Code
  themes), and those name the token they mirror.
- **Fonts come with the tokens.** `theme-tokens.css` @imports TASA Orbiter and Geist Mono.
  Don't load another mono.
- **Icons are `@lucide/svelte`.** Brand marks (the RunWisp logo) come from `Logo` or
  `@runwisp/ui/assets/runwisp-logo.svg`.
- **Theme is `.dark` on `<html>`** (Starlight: `data-theme`), persisted under
  `localStorage["runwisp:theme"]` as `auto | light | dark` or `<palette>-<light|dark>`. Use
  `ThemeToggle` / `themeStore`.
- **Palettes (Solarized, high contrast) only restate tokens.** They live in
  `theme-palettes.css` under `data-palette` on `<html>`, on top of light or dark, so a
  component never checks for one. High contrast drops the glass and outlines every card
  and bevel (`--rw-bevel-ring`), keeps text at 7:1 and outlines at 3:1.
- **Astro sites** (runwisp.com, docs) share `@runwisp/ui/astro/SiteFooter.astro`. It is
  plain scoped CSS, so it works without Tailwind.
- **Promote, don't fork.** If two apps need the same component, it belongs here. A
  one-app component stays in that app.
