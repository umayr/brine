# Managed secrets

Bind a secret your stack grants to a Vault KV v2 or Infisical reference, and
Brine writes the file Dill reads on the target (the `dill.secrets/1` contract).
Dill never contacts a provider. You can also [write the files
yourself](#files-written-by-others).

Files are `/var/lib/dill/secrets/<stack>/<name>` on Brine's machine (a paired
host keeps them in its agent's deploy folder). **They are on disk, unencrypted**,
so services start after a reboot. Root and each file's owner can read them. Keep
the folder out of backups. A secret revoked at the provider stays in its file
until the next operation or until you remove it.

**Rootful Docker or Podman only**, without user-namespace remapping. On others
Brine refuses Plan, Deploy, Start and Restart of a stack with bindings ("target
does not support managed secrets"), and Dill refuses any stack that grants
secrets. Nothing is sent or started.

## Configure providers

Pass a JSON policy with `--secret-providers <absolute-path>`. It is read at
startup; Brine does not start if it is refused and names the field or rule. Needs
sign-in on, and Linux for credential files.

Vault:

```json
{
  "version": 1,
  "providers": {
    "version": 1,
    "connections": {
      "vault": {
        "vault": {
          "endpoint": "https://vault.example.internal:8200",
          "mount": "kv",
          "pathPrefix": "brine",
          "tokenFile": { "path": "/etc/brine/providers/vault-token" }
        }
      }
    }
  }
}
```

Infisical (machine identity, Universal Auth):

```json
{
  "version": 1,
  "providers": {
    "version": 1,
    "connections": {
      "infisical": {
        "infisical": {
          "endpoint": "https://infisical.example.internal",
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

Put both under one `connections` to use both.

| Field | Meaning |
| --- | --- |
| `version`, `providers.version` | `1` |
| `connections.<name>` | Up to 128 letters, digits, `_`, `-`, `.`, not starting with `.`; at most 256 connections. Holds one of `vault`, `infisical`, `files` |
| `endpoint` | `https://` host and optional port only. No plain HTTP |
| `vault.mount` | KV v2 mount |
| `vault.pathPrefix` | Required. Binding `web/db` reads `kv/data/brine/web/db` |
| `vault.tokenFile.path` | File holding the token |
| `infisical.projectId`, `environment` | Project ID, environment slug |
| `infisical.folder` | `/` or a folder; bindings stay at or below it |
| `infisical.clientIdFile.path`, `clientSecretFile.path` | Identity credential files |

Other fields are refused. A `files` connection
(`{"sources":{"<name>":{"path":"..."}}}`) cannot be bound.

**File rules.** The policy must be a regular file (no symlink), no group or other
permissions, owned by Brine's user. Token and credential files are read at each
use (renewal needs no restart) and must be: a clean absolute path without
symlinks, a regular single-link file, `0400` or `0600`, owned by root or Brine's
user, with every parent owned by one of them and not group- or other-writable
(root-owned sticky folders are fine), holding one line of printable ASCII without
spaces, at most 8 KiB. Otherwise the operation fails with `secret acquisition
denied`.

**Private CA:** certificates are checked against system roots, with no skip. Point
`SSL_CERT_FILE` at your CA's PEM:

```sh
docker run ... -v /etc/brine/providers:/etc/brine/providers:ro \
  -e SSL_CERT_FILE=/etc/brine/providers/ca.pem ... \
  <image> ... --secret-providers /etc/brine/providers/policy.json
```

## Bind a secret

On the stack's **Variables** tab, the **Secrets** panel lists granted secrets,
whether Brine manages them, and the file status Dill reports for this machine
(unknown for hosts that are not connected, read-only or silent). Pick a
connection and reference; values are never typed. Secret and stack names match
`^[a-z][a-z0-9-]{0,62}$`, and the stack's `name` must equal the stack name. A
stack whose name has `_` or starts with a digit cannot use secrets; the panel
says so.

A name with a binding is **managed**: Brine writes its file. Any other is
**external**: Brine never writes, replaces or removes it.

## When files are written

Before Plan, Deploy, Start and Restart, including Git and webhook runs. Any
failure stops the operation and names only the secret and a fixed reason, never a
value, for example `secrets_unavailable: db-password (secret not found)`. A
granted secret with no binding and no usable file is named `db-password
(missing)`.

- **Owner and mode** come from the grant (`uid`, `gid`, `mode` `0400` or `0440`;
  default `0`, `0`, `0400`). All grants of a name must agree, and Dill refuses a
  file that differs.
- **Paired hosts** need rootful engine and deploy access. Values go only to that
  host over the agent's connection.
- **Startup** rewrites local files Brine wrote. It never starts containers.
  Remote files are rewritten at their next operation.
- Brine stores references, names, owners and modes in
  `<data-dir>/managed-secrets/`, never values.

**Rotate:** change the value or version pin, then **Plan**. Brine writes it
before planning and the review lists the services that read it. Nothing restarts
until you deploy, and without that running containers keep the old value.

### Removing files

Removing a binding removes its managed file before the next operation on each
target that got it. **Deleting a stack deletes its files only if you tick the
box on the stack page.** Otherwise local ones stay until you remove them, or the
name is reused and the next operation removes those the new stack does not bind.
Remote ones stay until the next operation on that host or until you remove them.

When a plan fails for a file, the page names it and why (`owner_mismatch`,
`missing`). A file that Brine or Dill did not write is refused by name. When
Brine cannot name it, run `dill secrets status` on the target.

## Files written by others

A secret file needs no binding. It must be a regular file (no symlink) of 1 to
65536 bytes, not group- or world-writable, with the grant's owner and mode. Do not
bind a name another writer owns: Dill will not overwrite it, so the operation is
blocked.

- Infisical Agent: template `destination-path`
  `/var/lib/dill/secrets/<stack>/<name>`.
- Vault Agent: template `destination` there, with matching `perms`, `user`,
  `group`.

## Folder

`--secrets-dir` (default `/var/lib/dill/secrets`) sets it on Brine's machine;
agents have their own. In a container mount it **at the same path** inside and
outside. The systemd unit's ordinary user cannot write root-owned files, so use
the container for stacks with secrets.

**In memory:** use a folder under `/run`
(`--secrets-dir /run/dill/secrets`, mounted at the same path). Values never touch
disk, but the engine starts containers at boot before Brine writes files again: a
service with a missing file stays stopped, even afterwards, until you start it
from its stack's page. Files you placed must be placed again, and the provider
login is still on Brine's disk.

Changing the folder: mount the new one, set the flag, then deploy each stack with
secrets once; its containers are recreated.

## Checking the Infisical provider

`BRINE_DISPOSABLE_DOCKER_CONTEXT=<context> bash scripts/qualify-infisical.sh`
tests it against a throwaway Infisical on a disposable Docker engine (it refuses
the default engine) and removes it afterwards.
