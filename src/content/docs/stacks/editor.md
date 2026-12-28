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

## Other files

A workspace stack can hold more Pkl files and plain files, such as `nginx.conf`. Press **Add file** next to the tabs, then **New** or **Upload**.

A service reads them with a relative path:

```pkl
amends "dill:schema@%VERSION%"

name = "web"
services {
  ["web"] {
    image = "docker.io/library/nginx:alpine"
    mounts {
      ["/etc/nginx/conf.d/default.conf"] { bind = "./nginx.conf"; readOnly = true }
    }
  }
}
```

A deploy copies the file to the host and restarts the services that use a changed one. [Stack data](/stacks/data/) says where.

:::caution
Uploaded files can be read by other users on the host, so put keys in [secrets](/stacks/secrets/). Scripts also lose their executable bit.
:::

Open a file to find **Set as entrypoint** and **Delete file**.

## Limits

- A stack holds up to 128 files and 4 MiB, the Pkl files included.
- Folders go up to 8 levels. A name cannot start with a dot or contain `..`.
- A file that is not text can be downloaded and replaced, not edited.
