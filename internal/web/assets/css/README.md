# Brine CSS

`index.css` is bundled by esbuild (`npm run build:css`) into `static/vendor/brine.css`,
which is committed like the other vendor outputs. `static/theme.css` holds every design
token and is served directly, before the bundle.

Layer order (fixed in `index.css`): `legacy, base, components, pages, utilities`.
Tailwind output and `../app.css` live in `legacy` and lose to everything else; move
rules out of `app.css` into a component or page file as each page migrates.

## Token tiers

1. **Primitives** (theme.css, per theme): neutral ladder `--n-*`, accents `--accent-*`,
   status hues `--hue-*`, syntax colours. The only place raw colours exist.
2. **Semantic** (theme.css, once): `--surface-*`, `--text-*`, `--line-*`, `--accent`,
   `--status-<tone>[-fill|-line]`, spacing, type, radius, motion, `--z-*`, shadows.
   References primitives only. Legacy `--color-*` names are aliases kept until the
   last redesign PR.
3. **Component** (top of each component file): `.ui-badge { --badge-fill: ... }`,
   derived only from semantic tokens. Components never contain colour literals
   (enforced by `npm run test:components`).

## Add a theme or change colours

Edit tier 1 in `theme.css` only: add a `:root[data-theme="name"]` block that defines
the same primitives as dark/light (the contract test checks light/dark parity), and add
the name to `themes` in `static/theme.js`. Change an accent by editing `--accent-*`.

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
`static/vendor/icons.json`; an unknown name is a template error. Runtime
`data-lucide` icons still work until they are migrated.
