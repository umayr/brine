---
title: The editor
description: Edit a stack's files in the browser, with suggestions and checks as you type.
---

The editor knows every setting of a stack file and marks mistakes before you save.

Open the stack, go to the **Compose** tab and press **Edit**. You need to be the owner.

![The editor with a list of suggestions open](shot:editor)

## Save

**Save** writes the file and deploys nothing. Press **Plan** on the stack's page next. A dot on a file's tab means that it is not saved.

If the file changed after you opened it, Brine does not save over it. Choose **Load the new one** or **Overwrite**.

To get an earlier version back, see [File versions](/stacks/file-versions/). A stack from Git has [its own rules](/stacks/git/).

## Help while you type

| You want | Do this |
|---|---|
| Suggestions | Type, or press `Ctrl+Space`, or **Suggest** on a touch screen |
| What a setting means | Point at its name, or press `F1` |
| The next problem | Press `F8` |
| To apply a fix | Press `Ctrl+.`, or `⌘.` on a Mac |
| A saved [block](/recipes/blocks/) | Press **Insert block** |
| To tidy the file | Press **Format** |
| To leave the editor by keyboard | Press `Esc`, then `Tab` |

Words from Compose, such as `mem_limit`, find the matching setting.

## Problems

Problems are underlined. The first one is named under the editor and opens to the others.

![One mistake underlined with its message](shot:editor-error)

When the quick checks find nothing, Dill checks the entrypoint too, after you stop typing. **Not checked** does not mean there are no problems. Press it to see why. **Validate** runs the check when you ask.

The entrypoint is the file that Brine reads first, `compose.pkl` unless you change it.

## More files

Press **Add file** next to the tabs, then **New** or **Upload**. Open a file to find **Set as entrypoint** and **Delete file**. To use a file such as `nginx.conf`, see [add files your app mounts](/stacks/variables/#add-files-your-app-mounts).

- A file that is not text can be downloaded and replaced, not edited.
- **Validate** and **Format** do not work on a file in a folder.
- The editor creates `.pkl` files at the top level only.
