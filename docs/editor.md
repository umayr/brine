# The stack editor

The editor on a stack's **Edit** page, and on **New stack** and **Building blocks**,
knows Dill's schema.

A dot on a file's tab means it is not saved. **Save** writes the file and
deploys nothing: **Plan** on the stack's page comes next. If the file changed
after you opened it, Save says so and lets you load the new one or save over it.
**Validate** and **Format** work on the text in the editor, saved or not.

- **Suggestions** as you type, with settings not yet set first. `Ctrl+Space`
  asks; so does **Suggest** on touch. Compose words such as `mem_limit` find
  Dill's names. On a computer, Enter onto an empty row lists what usually comes
  next with nothing picked, so Enter again is a blank line.
- **Help** on a name by pointing at it, or for the setting at the cursor with
  `F1` or **Help**, which also lists the keys and the file's schema version.
- **Insert block** adds a saved [building block](recipes.md).
- **Problems** are underlined. The first is named under the editor and opens to
  the others and Dill's own output. Press one, or `F8` for the next, to go to
  its line; `⌘.` or `Ctrl+.` applies its fix.
- `Tab` indents. To leave the editor by keyboard, press `Esc`, then `Tab`.

## Checks

The editor checks names, values, units, references and missing settings itself.
On the stack's entrypoint, **Dill also checks** after a pause in typing, once
those checks are clean. It never checks a file you have only opened.

- That check has **no network access**: `https:` reads and imports are refused,
  and so is downloading a package Pkl has not cached. It then says **Not
  checked**: press **Validate**, which can reach the network.
- It evaluates a private copy of the stack's folder, takes at most 5 seconds and
  runs one at a time. After one that takes more than 2 seconds, it stops for
  that page.
- **Not checked** is not "no problems". It opens to the reason.
- Checks as you type are not in the [audit log](audit-log.md). Refused ones and
  **Validate** are.

## Schema versions

Help follows the version the file amends. Brine reads the published package of
another version once, with its own Pkl. If it cannot, or the file amends a
package from elsewhere, it uses its own schema, marks no name as unknown and says
so under the editor.
