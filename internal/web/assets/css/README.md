# Brine CSS

`npm run build:css` bundles `index.css` into `static/vendor/brine.css`, which is committed. `static/theme.css` holds every design token and is served directly, before the bundle.

Layers, in order: `base` (reset and element defaults), `components` (one `ui-` file each), `pages` (layout only, one file per page; `pages/app.css`, the frame under the header, is imported last). There are no utility classes: reuse a component or add a page class.

## Tokens

| Tier | Where | Holds |
|---|---|---|
| 1 primitives | `theme.css`, per theme | `--n-*`, `--accent-<name>`, `--hue-*`, `--syntax-*`, `--pal-*`. The only raw colors |
| 2 semantic | `theme.css`, once | `--surface-*`, `--text-*`, `--line-*`, `--accent`, `--status-*`, `--code-*`, spacing, type, radius, motion, `--z-*`, shadows. References tier 1 |
| 3 component | top of each component file | such as `--badge-fill`, from tier 2 only |

`npm run test:components` rejects color literals and tier-1 names in components.

## Themes

Edit only `static/theme.css`:

- Change tier-1 values, or add a `:root[data-theme="name"]` block defining the same primitives as dark and light, and add the name to `themes` in `static/theme.js`.
- Accent: edit `--accent-*`; set `--pal-accent` to pin one color for every palette.
- Change tier 2 only to change what a role means.

`tests/theme-swap.spec.js` checks that overriding tier 1 alone re-themes both modes.

## Add a component

1. Create `components/<name>.css`: tier-3 tokens on the root class, `ui-` prefixed classes, ARIA state (`aria-selected`, `aria-expanded`, `aria-pressed`) instead of state classes, `prefers-reduced-motion` for animation, and the 680px breakpoint.
2. Import it in `index.css` with `layer(components)`.
3. If templates use it, add a `{{define "ui/<name>"}}` partial in `templates/ui/` (takes a `dict`) and a render case in `internal/web/ui_funcs_test.go`.
4. `npm run build:css && npm run test:components`

## Icons

`{{icon "name"}}` renders a Lucide icon inline. `npm run build:icons` collects names used by templates, Go and JS, plus `EXTRA` in `scripts/build-icons.mjs`, into `static/vendor/icons.json`; an unknown name is a template error. For an icon made in JS, copy the SVG children from `icons.json`.
