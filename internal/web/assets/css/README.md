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
- Accent: edit `--accent-*`; set `--pal-accent` to pin one color for every palette. Then draw Brine's icons again: `node scripts/draw-accent-icons.mjs`.
- Change tier 2 only to change what a role means.

`tests/theme-swap.spec.js` checks that overriding tier 1 alone re-themes both modes.

## What a page says

1. At rest a page holds names, marks, figures and actions: no sentence that explains, no word for what is normal, nothing that is empty, the default or the same in every row.
2. What is wrong speaks: a mark, two to four words, the one action that helps. Unknown, stale and unavailable count as wrong; they are never shown as fine or as empty.
3. What is changing takes one line, gone when it is done.
4. What cannot be undone explains itself in the dialog that asks, and the button there says what it does.
5. The rest opens in place behind the one sign, by click, tap or Enter; never only on hover.
6. Actions stay visible with their names, and every state is there in words for screen readers.

The parts for it. The comment at the top of each template says the rest.

**The first line**: `<div class="ui-head">` with the `<h1 class="ui-head-title">`, a `ui-head-spacer` and the page's buttons. A list the navigation names has a hidden h1 and begins with its `ui-toolbar`. The frame gives both their place and their width; a page sets neither.

**Blocks**: a page of blocks one under the other is a `ui-flow`: 16 px apart, and 32 above a section with a title. A page sets no margin of its own between them.

**Opens in place**, `ui/opens`: words with the sign after them. The part is any element with that ID; it needs no script and stays open when live updates draw the page again. Do not write a new `details`. Of the buttons with the same `data-opens-one`, one is open at a time.

```html
{{template "ui/opens" (dict "ID" "engine" "Text" "3 containers")}}
<div id="engine" hidden>…</div>
```

In a table row, or a line where the whole line opens, the line is a `ui-line` and its button has `Row`:

```html
<tr class="ui-line"><td>{{template "ui/opens" (dict "ID" $id "Text" .Name "Row" true)}}</td>…</tr>
```

**Notice**, `ui/alert`: `Level` is one of these, and a mark has the same shape and color wherever it stands.

| Level | Meaning | Mark | Color |
|---|---|---|---|
| `wrong` | something failed or is refused, or does damage | filled octagon with `!` | red |
| `waiting` | a person has to do or check something before it goes on | filled triangle with `!` | amber |
| `info` | news: nothing is wrong and nobody has to act | circle with `i` | blue |

Where it is not clear, it is `info`, unless the person loses something by not reading it. A page with nothing to do shows no amber. The others are `unknown` (never shown as fine or empty), `running` and `done`. `Why` opens in place. In a script: `BrineUI.alert(document, level, role, why)`, or `showToast(words, 'error', why)` where no place of its own is near.

```html
{{template "ui/alert" (dict "Level" "wrong" "Text" "Deploy failed" "Why" .Reason "Role" "status")}}
```

**List of things**, `templates/ui/lines.html`: every list of stacks, containers, images, networks and hosts has one line a thing: mark, name, version, the words of what is wrong, figures, actions, and what the line opens. On a phone a line has no action until it is opened, except the one that mends what is broken.

**Setting or form row**, `ui/row`: label, control, and help that opens from the label, or by itself when the entry is refused. Facts that are only read: `<dl class="ui-rows"><div><dt>File</dt><dd>…</dd></div></dl>`. In a form with the class `ui-stacked` the label stands above its control. With `data-entries` what is wrong with an entry is said under it, opening the part it is in: what the browser refuses, and what the server's answer names with `data-entry` (`refused-entries`).

```html
{{template "ui/row" (dict "For" "tries" "Label" "Tries" "Help" "Then an alert.")}}
<input class="ui-input" id="tries" name="tries" aria-describedby="tries-help">
{{template "ui/row-end"}}
```

**The end of a form**, `ui/save`: the button under the controls and, beside it, what became of it. `Answer` is the id htmx puts the answer in; a page that is loaded again passes `Error` and `Done`. `ui/password` is the row for the owner's password. In a part with
`data-save-changed` the button shows once its form differs from what is saved, or something there is wrong.

```html
{{template "ui/save" (dict "Answer" "git-result")}}
```

**A feature an owner switches**, `ui/switch`: the switch, its state, and the owner's password where the change weakens protection. A form with rows of its own writes `ui/switch-row`, those, then `ui/switch-end`. What an option fixes reads `ui/by-option`, what the settings file fixes `ui/by-file`. **A page that needs webhooks while they are off**, `ui/off`.

```html
{{template "ui/switch" (dict "S" .Switch "Label" "Console on this host" "Weakens" "on")}}
{{template "ui/off" (dict "Label" "Alerts")}}
```

**Off until Brine is started with an option**, `ui/flag`: the row reads "Off" and opens to the line to add. **Text to take along**, `ui/copy`: the text and its Copy button. **A button that opens a part**, `ui/opens-button`, for the steps of something done outside Brine.

```html
{{template "ui/flag" (dict "Label" "Secret providers" "Line" "--secret-providers /etc/brine/providers.json")}}
{{template "ui/copy" (dict "Text" .Token "What" "the token")}}
{{template "ui/opens-button" (dict "ID" "let-in" "Text" "Let others in")}}
```

**Empty**, `ui/empty`: what is not there, and the one action that changes it. Inside a part of a page, one line: `<p class="ui-none">No containers</p>`.

```html
{{template "ui/empty" (dict "Icon" "layers" "Title" "No stacks" "ActionLabel" "New stack" "ActionHref" "/stacks/new")}}
```

**A button that asks first**: `hx-confirm` with `data-ask`, or on a form's button `data-confirm` with `data-confirm-title`. The title is also the name of the button that does it, so write "Delete run", not "Are you sure?". `data-confirm-keep` names the other one where "Cancel" could be misread.

**Sizes.** Type: 12, 13, 14, 16 (a section's title, `--font-size-lg`) and 22 px (the page's, `--font-size-xl`). Space: 4, 8, 12, 16, 24, 32, 48 px (`--space-1`, `-2`, `-3`, `-4`, `-6`, `-8`, `-12`). Width: the bar and the page share their sides and grow to `--width-app`, then are centred together. `--width-text` is for reading and forms, `--width-page` for notices and for a whole page that is read or filled in: its template says `{{define "frame"}} ui-app-read{{end}}`. A field's edge is `--line-control`.

## Add a component

1. Create `components/<name>.css`: tier-3 tokens on the root class, `ui-` prefixed classes, ARIA state (`aria-selected`, `aria-expanded`, `aria-pressed`) instead of state classes, `prefers-reduced-motion` for animation, and the 680px breakpoint.
2. Import it in `index.css` with `layer(components)`.
3. If templates use it, add a `{{define "ui/<name>"}}` partial in `templates/ui/` (takes a `dict`) and a render case in `internal/web/ui_funcs_test.go`.
4. `npm run build:css && npm run test:components`

## Icons

`{{icon "name"}}` renders a Lucide icon inline. `npm run build:icons` collects names used by templates, Go and JS, plus `EXTRA` in `scripts/build-icons.mjs`, into `static/vendor/icons.json`; an unknown name is a template error. For an icon made in JS, copy the SVG children from `icons.json`.
