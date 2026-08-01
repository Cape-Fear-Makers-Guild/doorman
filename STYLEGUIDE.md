# Doorman dashboard style guide

The visual language for the web dashboard (`internal/web`, templ + htmx). It's a
teal-accented, token-driven system that works in light and dark, uses only the
system font stack, and ships no external fonts, CSS, or images — the dashboard
may run air-gapped next to a door.

There is a **live version** of this guide at **`/styleguide`** in the running
dashboard. It renders every token and component below with the real stylesheet,
so it never drifts. Prefer it when you want to see, not read.

## Where it lives

All styling is defined once, as CSS custom properties plus component rules, in
the `style()` templ in [`internal/web/layout.templ`](internal/web/layout.templ).
Page templates never hardcode colours or spacing — they only use the class names
listed under [Components](#components). To re-theme, change the tokens; to restyle
a component, change its rule. After editing any `.templ`, regenerate with
`go tool templ generate ./...` (templ is wired as a Go tool in `go.mod`) and
commit the generated `_templ.go` files.

## Design tokens

Tokens are declared on `:root` for light mode and remapped in a
`@media (prefers-color-scheme: dark)` block, so every surface — not just the page
background — adapts to dark mode.

### Colour

| Token | Light | Dark | Use |
|-------|-------|------|-----|
| `--bg` | `#eef1f5` | `#0e1116` | page background |
| `--surface` | `#ffffff` | `#161b22` | cards, tiles, tables |
| `--surface-2` | `#f1f4f7` | `#1d232c` | hover, table headers, key column |
| `--border` | `#e0e5ea` | `#262d37` | hairlines |
| `--border-strong` | `#cdd5dd` | `#333c48` | inputs, buttons |
| `--text` | `#10151b` | `#e6eaef` | body text |
| `--text-muted` | `#5a6672` | `#97a2ae` | secondary text |
| `--accent` | `#0d9488` | `#2dd4bf` | primary actions, links, active nav |
| `--accent-hover` | `#0f766e` | `#5eead4` | accent hover |
| `--accent-fg` | `#ffffff` | `#05201c` | text/icon on an accent fill |
| `--accent-subtle` | `rgba(13,148,136,.12)` | `rgba(45,212,191,.15)` | active-nav pill, tints |
| `--ok` | `#1a7f37` | `#3fb950` | active / applied |
| `--warn` | `#9a6700` | `#d29922` | flagged / ending soon |
| `--bad` | `#cf222e` | `#f85149` | errors / danger |

Each status colour has a matching `--{ok,warn,bad}-subtle` tint used as the badge
background. **Teal is the brand accent only** — it is deliberately distinct from
the green/amber/red status semantics so "active" never reads as "a button".

### Scale

- **Spacing** `--sp-1 … --sp-6` = `.25 / .5 / .75 / 1 / 1.5 / 2` rem. Use these
  instead of ad-hoc rem values.
- **Radius** `--r-sm` 5px, `--r-md` 8px, `--r-lg` 12px, `--r-pill` 999px.
  Inputs/buttons use `md`, cards/tables use `lg`, badges use `pill`.
- **Type** system stack via `--font`; monospace via `--font-mono` (used for
  `<code>` and token names). Body is 15px / 1.5. Headings: h1 1.55rem, h2 1.15rem,
  h3 0.95rem.
- **Effects** `--shadow-sm` (cards, header), `--shadow-md` (hover lift),
  `--focus` (accent focus ring).

## Components

Templates reference this stable set of class names; keep them when adding markup.

| Class / element | What it is |
|-----------------|-----------|
| `header` + `.brand` + `.nav-links a` (`.active`) | top nav: brand mark, tab links, teal active pill |
| `.tiles` / `.tile` (`.n`, `.l`) | stat cards with an accent edge, big number + uppercase label |
| `table`, `th`, `td` | card-style table: rounded surface, shaded header, row hover |
| `.badge` + `.badge-{ok,warn,bad,muted,accent}` | status pill; tinted background + coloured text. Variant string comes from Go (`view.go`); text may be untrusted and is escaped by templ (`badge.templ`) |
| `button`, `button.primary`, `button.danger` | secondary (default), teal primary, outline danger — all with focus rings. `[disabled]` dims and blocks the hover state |
| `.link-card` (`.link-sides` / `.link-side` / `.link-system` / `.link-name` / `.link-confirm`) | side-by-side comparison card used by the Links page: one column per system, badge + confirm button on the right |
| `input[type=search]` | filter box with an accent focus ring |
| `.muted`, `.empty`, `a.rowlink` | secondary text, empty-state note, inherit-colour row link |

Global `:focus-visible` gets an accent outline for keyboard accessibility.

## Adding or changing UI

1. Reuse an existing class above whenever possible — that's what keeps pages
   consistent for free.
2. Need a new colour or measurement? Add a **token** and reference it, rather
   than hardcoding a literal. Make sure it has a dark-mode value.
3. Never add a web font, CDN link, or remote image. Inline SVG (see the nav's
   `doorGlyph`) is the way to add iconography.
4. Regenerate templ, then capture screenshots (see
   [CLAUDE.md](CLAUDE.md#sharing-screenshots-of-ui-changes)) and eyeball the
   `/styleguide` page in both colour schemes before committing.
