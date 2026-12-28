---
title: Add an app from the catalog
description: Start an app from a short form, keep it up to date with the catalog and add your own.
---

Start a ready-made app by filling in a short form.

:::caution
A new stack uses any volume or secret file an earlier stack of that name left. A new database password does not open an old database.
:::

## Create an app

1. Choose **New stack** and press an app. Only an owner can use the catalog.
2. Fill in the form. What it fills in itself, such as name and port, is under the button.
3. Press **Create**. Brine makes a stack and plans it.
4. Read the plan and apply it.

![The app catalog](shot:catalog)

| App | Its ports listen on |
|---|---|
| Actual Budget, Forgejo, FreshRSS, Homepage, Jellyfin, Linkding, Mealie, Miniflux, n8n, Paperless-ngx, Uptime Kuma, Vaultwarden | All addresses of the host |
| PostgreSQL, Redis, web service | `127.0.0.1` only. Change `hostIp` in `main.pkl` to open them |

Brine writes passwords to the host as [secrets](/stacks/secrets/) and never shows them again. Where the form allows, leave one empty and Brine makes it up. It cannot write that one again, so a moved stack needs a new one.

![One app of the catalog with its questions](shot:catalog-app)

## Take a newer recipe

1. On the stack's page, find **Newer recipe** and press **Review**.
2. Where your edits overlap, pick yours or the catalog's.
3. Press **Accept**. It saves and deploys nothing.

**Skip** hides the offer until the app changes again. Stacks from Git get no offer.

## Add your own catalog

A catalog is a Git repository with one folder per app.

:::caution
Read an app before you deploy it. It can ask for anything a recipe can, such as folders of the host.
:::

1. Open **Settings → Catalogs**.
2. Add the repository's address and branch.
3. Press **Refresh** to fetch it again later.

<details>
<summary>If the form says <b>Cannot store secrets</b></summary>

Miniflux, Linkding and Paperless-ngx need a rootful host without user-namespace remapping. They also need a lower-case stack name. A paired host must be connected.

</details>

<details>
<summary>Write an app for your catalog</summary>

Each app folder holds a `compose.pkl` and an `app.json`. The recipe needs a `name` and reads only variables that the form sets.

```json title="app.json"
{
  "format": 1,
  "name": "Example",
  "about": "One line about it.",
  "website": "https://example.com",
  "inputs": [
    { "name": "port", "label": "Port", "type": "port", "variable": "PORT", "default": "8080", "required": true },
    { "name": "password", "label": "Password", "type": "secret", "secret": "password", "required": true }
  ]
}
```

| `type` | Value |
|---|---|
| `text`, `number`, `port` | As named |
| `folder` | A full path on the host |
| `address` | An `http` or `https` address |
| `choice` | One of `choices` |
| `yesno` | `"true"` or `"false"` |
| `secret` | A secret the recipe grants |

A secret has no default. With `"generate": true`, Brine can make it up. `"icon"` names one of Brine's own icons. Removing a catalog keeps the stacks made from it.

</details>
