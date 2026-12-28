---
title: App catalog
description: Start an app from a short form, keep it up to date with the catalog and add your own.
---

Start a ready-made app by answering a few questions. Only an owner can use the catalog.

## Create an app

1. Choose **New stack** and press an app.
2. Fill in the form. What the form fills in itself, such as the name and port, is under the button.
3. Press **Create**. Brine makes a stack and plans it. Nothing is deployed until you apply.

![The app catalog](shot:catalog)

Built in: Actual Budget, Forgejo, FreshRSS, Homepage, Jellyfin, Linkding, Mealie, Miniflux, n8n, Paperless-ngx, Uptime Kuma and Vaultwarden. Their data is in named volumes, and their ports are open on all addresses of the host.

![One app of the catalog with its questions](shot:catalog-app)

Passwords are written to the host as [secrets](/stacks/secrets/) and never shown again. Where the form says so, leave a field empty and Brine makes one up. It cannot show it or write it again, so a stack moved to another host needs a new one.

:::caution
A volume or secret file left by an earlier stack of the same name is used again. A new database password does not open an old database.
:::

Miniflux, Linkding and Paperless-ngx need a host that can hold secrets (rootful, no user-namespace remapping) and a lower-case stack name. Otherwise the form says **Cannot store secrets** and makes nothing. A paired host must be connected.

## Take a newer recipe

When the catalog's app changes, the stack's page shows **Newer recipe**. Press **Review** to see the change applied to your file. Where your edits overlap, pick yours or the catalog's. **Accept** saves and deploys nothing, and **Skip** hides the offer until the app changes again. Stacks from Git get no offer.

## Add your own catalog

A catalog is a Git repository with one folder per app. Under **Settings → Catalogs**, add its address and branch, and press **Refresh** to fetch it again.

:::caution
Read an app before you deploy it: it can ask for anything a recipe can, such as folders of the host.
:::

Each app folder holds a `compose.pkl` and an `app.json`. The recipe needs a `name` and reads only variables that the form sets:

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

A secret has no default. With `"generate": true`, Brine can make it up. `app.json` can be up to 16 KiB, and `"icon"` names one of Brine's own icons. A repository holds up to 100 apps, and you can add 10 catalogs. Removing one keeps the stacks made from it.

## Databases and a web service

Ready-made PostgreSQL, Redis and web service stacks are among the apps too. Their ports listen on `127.0.0.1` only, so change `hostIp` in `main.pkl` to reach them from another machine. **Building blocks** in the [editor](/stacks/editor/) are snippets you can reuse.
