# UI components

For contributors. The UI is Go templates, HTMX and Brine's own CSS; no Tailwind,
DaisyUI or runtime icon library. Token tiers, themes and adding components are in
[the CSS guide](../internal/web/assets/css/README.md).

- `internal/web` has a type for each area of pages, such as `routinePages` in
  `routines.go`: its `routes` lists the addresses, and its methods, data and template
  names stand below. What several areas need is on `Handler`, in `handler.go` and
  `shared.go`. A new page is a line in `routes` (`r.short` and `r.long` have a
  request timeout, `r` has none), a method that calls `h.render` with data that
  embeds `pageData` from `h.head`, a template, and its line in
  `internal/server/testdata/routes.txt`.
- Edit design tokens in `internal/web/static/theme.css`; it needs no CSS build,
  but it is embedded, so shipping it needs a new binary. Rebuild web assets
  (`npm run build:web`) after changing `internal/web/assets/`.
- Use `ui-` components (`ui-panel`, `ui-button` with `-primary`, `-secondary`,
  `-ghost`, `-outline`, `-danger`; `ui-input`,
  `ui-field`, `ui-table`, `ui-dialog`, `ui-toasts`). There are no utility
  classes.
- What a page says, and the parts for it (`ui/opens`, `ui/alert`, `ui/row`,
  `ui/empty`), is in `internal/web/assets/css/README.md`.
- Say a state with `ui/state` (a mark, and words unless fine) and news with
  `ui/alert`; `ui/pips`, `ui/meter`, `ui/here` and a `data-tip` tooltip are the
  other shared parts. Each template under `templates/ui/` says how to call it.
  `ui/container-tree` lists one host's containers by stack; actions are on the
  container's page, not in the list.
- On a phone (680 px and below) `ui/bar` is the fixed bar of places, with a
  `ui-sheet` dialog behind More. A page takes the bar for its own actions by
  giving their group the classes `ui-bar ui-bar-actions`; with `data-bar-actions`
  and an `#actions-sheet`, buttons marked `data-bar` stay on the bar and the rest
  move to the sheet, each with its `ui-action-does` line. `ui-bar-apply` is a
  plan's bar and outranks both. A detail page names its way up in the header
  with `{{define "back"}}{{template "ui/back" …}}{{end}}`. Keep one set of
  actions for every width.
- Words use `--font-family`; code, images, ports, versions, logs, raw status,
  diffs and the editor use `--font-family-code`.
- Style with `--surface-*`, `--text-*`, `--line-*` and `--accent`. Status colors
  are independent of the accent. Do not lower foreground text opacity; check
  light and dark contrast. Media queries need literal values.
- Keep form names, IDs, HTMX targets, CSRF handling and escaping when editing
  templates.
- Browser preferences live in localStorage as `theme`, `brine-accent` (sage,
  glacier, lilac, sand, rose, graphite) and `brine-density` (comfortable,
  compact), set by `static/theme.js`.

`--dev` (run from the repository root) reads templates and static files from disk
on each request. It follows symlinks, so use a trusted tree.

## Checks

```sh
npm ci && npm run build:web && npm run test:components
npx playwright install chromium && npm run test:ui
```

The browser suites use disposable fixtures with no engine or Dill, so they are
not lifecycle tests. On Linux set `TMPDIR` to a private folder outside `/tmp`: Brine
keeps no sign-ins below a folder others can write to, and nor does its fixture. Screenshots go to `test-results/`. Set
`BRINE_FIXTURE_BASE_URL` to reuse a running fixture,
`BRINE_VISUAL_BASE_URL` and `BRINE_VISUAL_PASSWORD` for an external login target,
and `BRINE_CREDENTIAL_FIXTURE_DIR` (a private folder as for the
[data folder](https://brine.umayr.ca/access/security/#protect-the-data)) to test the real credential flow. Ports
and other settings are in the [README](../README.md#development). Check keyboard
and responsive behavior by hand.
