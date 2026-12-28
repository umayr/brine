---
title: Vault and Infisical
description: Connect Brine to Vault or Infisical with a small file, so that it can read your apps' secrets.
---

Brine reads secrets from Vault or Infisical when a file on its machine says where they are. You name that file with `--secret-providers` when Brine starts.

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

To use both, put both under one `connections`. The name of a connection, such as `vault`, is what you choose from when you [bind a secret](/stacks/secrets/).

| Field | Meaning |
|---|---|
| `endpoint` | The `https://` address, with a port if needed. Plain HTTP is refused |
| `mount`, `pathPrefix` | Brine reads only below this prefix. With the file above, the path `web/db` is `kv/data/brine/web/db` |
| `projectId`, `environment` | The project's ID and the environment's short name |
| `folder` | Brine reads only in this folder and below. `/` is the whole project |
| `caFile` | For a certificate from your own authority: `{ "path": "/etc/brine/providers/ca.pem" }` |

## Protect the files

| File | Must be |
|---|---|
| The JSON file | Owned by the user that Brine runs as, closed to group and others (`0600`) |
| Token and identity files | One line each, mode `0600` or `0400`, owned by root or Brine's user, in folders that nobody else can write to |

None may be a symlink. In a container, mount the folder at the same path, read-only.

## Start Brine with it

Add `--secret-providers /etc/brine/providers.json` and restart Brine. It needs sign-in and Linux. **Settings → Secrets** then lists the connections.

If the file has a mistake, Brine does not start, and its log names the field. If a deploy says `secret acquisition denied`, a token or identity file breaks a rule above.

You can replace a token or identity file without a restart. A change to the JSON file or the CA file needs one.
