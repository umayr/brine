# Managed secrets

Give a secret your stack grants a source, a Vault KV v2 or Infisical reference or
a [value you type](#type-a-value), and Brine writes the file Dill reads on the
target (the `dill.secrets/1` contract). Dill never contacts a provider. You can also [write the files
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
| `vault.caFile.path`, `infisical.caFile.path` | Optional. Certificates of your own authority; see **Private CA** |
| `infisical.projectId`, `environment` | Project ID, environment slug |
| `infisical.folder` | `/` or a folder; bindings stay at or below it |
| `infisical.clientIdFile.path`, `clientSecretFile.path` | Identity credential files |

Other fields are refused. A `files` connection
(`{"sources":{"<name>":{"path":"..."}}}`) cannot be bound.

**File rules.** The policy must be a regular file (no symlink), no group or other
permissions, owned by Brine's user. Token and credential files are read at each
use, for Infisical once for each deploy (renewal needs no restart), and must be: a
clean absolute path without symlinks, a regular single-link file, `0400` or
`0600`, owned by root or Brine's user, with every parent owned by one of them and
not group- or other-writable (root-owned sticky folders are fine), holding one
line of printable ASCII without spaces, at most 8 KiB. Otherwise the operation
fails with `secret acquisition denied`.

**Private CA:** certificates are checked against the system's roots, with no skip.
For a server with a certificate from your own authority, name a PEM file of that
authority's certificates in its connection, and it trusts only those:
`"caFile": {"path": "/etc/brine/providers/ca.pem"}`. The file must not be writable
by its group or others. Brine reads it when it starts, and refuses the policy when
it is missing or holds no certificate.

## Bind a secret

On the stack's **Variables** tab, the **Secrets** panel lists granted secrets,
whether Brine manages them, and the file status Dill reports for Brine's own host
(unknown for hosts that are not connected, read-only or silent). In a secret's
row, **Bind** it to a connection and reference, or
**Set** its [value](#type-a-value); **Bind another name** is for one the source does
not grant. An Infisical folder starts as the connection's own. Secret and stack
names match
`^[a-z][a-z0-9-]{0,62}$`, and the stack's `name` must equal the stack name. A
stack whose name has `_` or starts with a digit cannot use secrets; the panel
says so.

Until each granted secret has a value, the owner sees **N secrets missing** on
every tab of the stack's page, with **Set** for a browser sign-in; a Plan refused
for one says so too. A bound secret counts as having a value. If the stack's host
cannot be asked, the page claims neither way.

A name with a binding or a typed value is **managed**: Brine writes its file.
Any other is **external**: Brine never writes, replaces or removes it.

## As a variable

An app that reads a password only from a variable names it in the grant:
`secrets { ["db-password"] { variable = "DB_PASSWORD" } }`. The secret is bound or
typed as any other. [What the app and the engine then see](../dill/docs/secrets.md#as-a-variable).

## Type a value

An owner can type the value of a granted secret (1 to 65536 bytes, several lines
allowed): **Set**, or **Change** once there is one. **Save value** writes it at once to the stack's host with the grant's owner and
mode. **Enter** saves too; **Shift+Enter** makes a new line, and a pasted value
keeps its lines. Nothing is deployed or restarted; **Plan** shows which services are
recreated. No provider is needed.

- Brine records that it was typed, by whom, when and for which host. It never
  keeps the value, its length or a digest, and never shows it.
- A browser's CRLF is stored as LF. Otherwise the file is exactly what you typed;
  Brine says if it ends in a newline or space.
- Open Brine over HTTPS. Otherwise the value crosses the network unencrypted.
- Success means the host answered so. With no answer the page says **not known**,
  and nothing runs on that file until you set it again with **Change**.
- Brine cannot write it again. Plan, Deploy, Start, Restart, jobs, triggers and
  schedules refuse, naming the secret, when the file is missing or its owner or
  mode no longer matches, or after the stack moves to another host: set it again.
- To switch a secret from typed to bound, remove the value first. Setting a value
  over a binding replaces it.
- On a stack that [needs a second person](deploying.md#needs-a-second-person),
  typing counts as changing a secret binding.

## When files are written

Bound values are written before Plan, Deploy, Start and Restart, including Git and
webhook runs; typed values only when you save them. Any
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
- Brine stores references, names, owners, modes and who typed what, in
  `<data-dir>/managed-secrets/`, never values.

**Rotate:** change the value or version pin, then **Plan**. Brine writes it
before planning and the review lists the services that read it. Nothing restarts
until you deploy, and without that running containers keep the old value.

### Removing files

Removing a binding or a typed value removes its managed file before the next
operation on each target that got it. **Deleting a stack deletes its files only if you tick the
box on the stack page.** Otherwise they stay, on Brine's machine or a paired host,
until you remove them or a new stack of that name runs there. Its next operation
first removes those it has no source for, and does not run if it cannot.

A stack that was moved leaves its files on the old host for the old copy. A new
stack of its name there writes and removes none until the move is ended on that
host; after that its next operation removes or writes over them.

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
from its stack's page. Typed values must be set again. Files you placed must be
placed again, and the provider
login is still on Brine's disk.

Changing the folder: mount the new one, set the flag, then deploy each stack with
secrets once; its containers are recreated.

## Checking the Infisical provider

`BRINE_DISPOSABLE_DOCKER_CONTEXT=<context> bash scripts/qualify-infisical.sh`
tests it against a throwaway Infisical on a disposable Docker engine (it refuses
the default engine) and removes it afterwards.
