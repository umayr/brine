---
title: Edit a stack's files
description: Edit a stack's files in the browser, with suggestions and checks as you type.
---

Change a stack's files in the browser, with mistakes marked before you save.

## Edit and save

1. Open the stack's **Compose** tab and press **Edit**. You need to be the owner, or have [**Edit**](/access/people/#give-access) on the stack.
2. Change the file. A dot on its tab means that it is not saved.
3. Press **Save**. Nothing is deployed.
4. Press **Plan** on the stack's page.

![The editor with a list of suggestions open](shot:editor)

If the file changed after you opened it, Brine does not save over it. Choose **Load the new one** or **Overwrite**.

To undo a save, [restore an earlier version](/stacks/file-versions/). A stack from Git has [its own rules](/stacks/git/).

## Get help while you type

| You want | Do |
|---|---|
| Suggestions | Type, press `Ctrl+Space`, or press **Suggest** on a touch screen |
| What a setting means | Point at its name, or press `F1` |
| The next problem | Press `F8` |
| To apply a fix | Press `Ctrl+.`, or `⌘.` on a Mac |
| A saved [block](/recipes/blocks/) | Press **Insert block** (owner only) |
| To tidy the file | Press **Format** |
| To leave the editor by keyboard | Press `Esc`, then `Tab` |

Words from Compose, such as `mem_limit`, find the matching setting.

## Fix problems

Problems are underlined. The first one is named under the editor, and opens to the others.

When quick checks find nothing, Dill checks the entrypoint too, after you stop typing. **Not checked** does not mean that there are no problems. Press it to see why, or press **Validate**.

## Add a file

1. Press **Add file** next to the tabs.
2. Press **New** or **Upload**.

Files are coloured by their name: YAML, JSON, TOML, INI, Lua, shell, nginx, XML and Dockerfile.

To use a file such as `nginx.conf`, [mount it in the app](/stacks/variables/#add-files-your-app-mounts).

<details>
<summary>Work with other files, or change the entrypoint</summary>

- A file that is not text can be downloaded and replaced, not edited. In a stack from Git it can only be downloaded.
- In a stack from Git, files with names such as `.env` or `server.key` are not listed or saved.
- **Validate** and **Format** do not work on a file in a folder.
- A new `.pkl` file goes at the top level. Other files can be in folders, such as `conf/nginx.conf`.
- Brine reads the entrypoint first, `compose.pkl` unless you change it. Open a file to find **Set as entrypoint** and **Delete file**.

</details>
