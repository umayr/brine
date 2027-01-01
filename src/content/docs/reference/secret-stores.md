---
title: Connect Vault or Infisical
description: Connect Brine to Vault or Infisical in Settings or with a small file, so that it can read your apps' secrets.
---

Let Brine read your apps' secrets from Vault or Infisical.

Sign-in must be on. Connect in **Settings**, or with a file on the server if you keep your setup in files.

## Connect in Settings

Only an owner can do this.

1. Open **Settings → Secrets** and press **Add provider**.
2. Choose **Vault** or **Infisical** and type a **Name**, such as `vault`.
3. Fill in the **Address**, where the secrets are, and the token or client ID and secret.
4. For your own certificate authority, paste its certificate.
5. Type your password and press **Add**. Brine tries the connection first and saves it only if it works.
6. [Bind a secret](/stacks/secrets/) and choose the connection by its name.

![The form that connects Vault](shot:provider)

Vault needs a KV version 2 store and a token that may look itself up. Infisical needs a machine identity with Universal Auth. Brine reads only below the **Path prefix** or **Folder**.

Brine never shows the token again. After a new address or certificate authority, type it again. It is left out of [Brine's backups](/backups/brine/), so type it again after a restore too.

## Connect with a file

This needs Linux. A page cannot change these connections, and a file wins a name that both have.

For Vault:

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

For Infisical:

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

### Protect the files

| File | Must be |
|---|---|
| The JSON file | Owned by the user that Brine runs as, mode `0600` |
| Token and identity files | One line each, mode `0600` or `0400`, owned by root or Brine's user, in folders that nobody else can write to |

None may be a symlink. In a container, mount the folder at the same path, read-only.

### Start Brine with it

1. Add `--secret-providers /etc/brine/providers.json` and restart Brine.
2. Check that **Settings → Secrets** lists the connections.

| You see | Do |
|---|---|
| Brine does not start | Fix the field that its log names |
| `secret acquisition denied` | Fix the token or identity file by the rules above |

<details>
<summary>Change a token or the file later</summary>

Replacing a token or identity file needs no restart. A change to the JSON file or the CA file needs one.

</details>
