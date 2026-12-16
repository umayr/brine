# Brine CSS

`index.css` is bundled by esbuild (`npm run build:css`) into `static/vendor/brine.css`,
which is committed like the other vendor outputs. `static/theme.css` holds every design
token and is served directly, before the bundle.

Layer order (fixed in `index.css`): `base, components, pages`. `base.css` is a small reset
plus element defaults; `components/` holds one `ui-` prefixed file per component; `pages/`
holds one file per page for layout only, plus `pages/app.css` (the frame under the shell
header), imported last. There are no utility classes: reuse a component, or add a page class.

## Token tiers

1. **Primitives** (theme.css, per theme): neutral ladder `--n-*`, accents `--accent-<name>`,
   status hues `--hue-*`, syntax colours `--syntax-*`, scrim and shadow colours `--pal-*`.
   The only place raw colours exist.
2. **Semantic** (theme.css, once): `--surface-*`, `--text-*`, `--line-*`, `--accent`,
   `--status-<tone>[-fill|-line]`, `--code-*`, spacing, type, radius, motion, `--z-*`, shadows.
   References primitives only.
3. **Component** (top of each component file): `.ui-badge { --badge-fill: ... }`,
   derived only from semantic tokens. Components never contain colour literals or
   tier-1 names (both enforced by `npm run test:components`).

## Add or change a theme

A theme is edited in `static/theme.css` and nowhere else:

1. Tier 1 only. Change the primitive values, or add a `:root[data-theme="name"]` block that
   defines the same primitives as dark and light (the contract test checks parity), and add
   the name to `themes` in `static/theme.js`. To change an accent, edit `--accent-*`; to
   pin one colour for every palette set `--pal-accent`.
2. Tier 2 maps meaning (`--surface-panel: var(--n-1)`). Touch it only to change what a
   role means, not to change a colour.
3. Components and pages use tier 2 (or their own tier-3 tokens), so they follow without edits.
   `tests/theme-swap.spec.js` proves it by overriding only tier-1 primitives in both modes.

## Add a component

1. Create `components/<name>.css`: declare tier 3 tokens on the root class, use semantic
   tokens, prefix every class with `ui-`, use ARIA state (`aria-selected`,
   `aria-expanded`, `aria-pressed`) instead of state classes, handle
   `prefers-reduced-motion` for any animation, and cover the 680px breakpoint.
2. Import it in `index.css` with `layer(components)`.
3. If templates use it, add a `{{define "ui/<name>"}}` partial in
   `templates/ui/` (takes a `dict`) and a render case in `internal/web/ui_funcs_test.go`.
4. Run `npm run build:css && npm run test:components`.

## Icons

`{{icon "name"}}` renders a Lucide icon inline. `npm run build:icons` collects the names
used by templates, Go and JS (plus `EXTRA` in `scripts/build-icons.mjs`) into
`static/vendor/icons.json`; an unknown name is a template error. Nothing ships the Lucide
library: for an icon created in JS, copy the SVG children from `icons.json`.
