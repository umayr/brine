---
title: Connect Vault or Infisical
description: Connect Brine to Vault or Infisical with a small file, so that it can read your apps' secrets.
---

Let Brine read your apps' secrets from Vault or Infisical.

It needs Linux and sign-in turned on.

## Write the file

For Vault, with a KV version 2 store:

```json title="/etc/brine/providers.json"
{
  "version": 1,
  "providers": {
    "version": 1,
    "connections": {
      "vault": {
        "vault": {
          "endpoint": "https://vault.example.com:8200",
          "mount": "kv",
          "pathPrefix": "brine",
          "tokenFile": { "path": "/etc/brine/providers/vault-token" }
        }
      }
    }
  }
}
```

For Infisical, with a machine identity that uses Universal Auth:

```json title="/etc/brine/providers.json"
{
  "version": 1,
  "providers": {
    "version": 1,
    "connections": {
      "infisical": {
        "infisical": {
          "endpoint": "https://infisical.example.com",
          "projectId": "00000000-0000-0000-0000-000000000000",
          "environment": "prod",
          "folder": "/brine",
          "clientIdFile": { "path": "/etc/brine/providers/infisical-client-id" },
          "clientSecretFile": { "path": "/etc/brine/providers/infisical-client-secret" }
        }
      }
    }
  }
}
```

To use both, put both under one `connections`.

| Field | Meaning |
|---|---|
| `endpoint` | The `https://` address, with a port if needed. Plain HTTP is refused |
| `mount`, `pathPrefix` | Brine reads only below this prefix. Above, the path `web/db` is `kv/data/brine/web/db` |
| `projectId`, `environment` | The project's ID and the environment's short name |
| `folder` | Brine reads only in this folder and below. `/` is the whole project |
| `caFile` | For your own certificate authority: `{ "path": "/etc/brine/providers/ca.pem" }` |

## Protect the files

| File | Must be |
|---|---|
| The JSON file | Owned by the user that Brine runs as, mode `0600` |
| Token and identity files | One line each, mode `0600` or `0400`, owned by root or Brine's user, in folders that nobody else can write to |

None may be a symlink. In a container, mount the folder at the same path, read-only.

## Start Brine with it

1. Add `--secret-providers /etc/brine/providers.json` and restart Brine.
2. Check that **Settings → Secrets** lists the connections.
3. [Bind a secret](/stacks/secrets/) and choose a connection by its name, such as `vault`.

| You see | Do |
|---|---|
| Brine does not start | Fix the field that its log names |
| `secret acquisition denied` | Fix the token or identity file by the rules above |

<details>
<summary>Change a token or the file later</summary>

Replacing a token or identity file needs no restart. A change to the JSON file or the CA file needs one.

</details>
