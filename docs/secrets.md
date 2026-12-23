# Managed secrets

Brine can write the files that ordinary Dill deployments read as secrets. It
implements the `dill.secrets/1` contract.

> With a paired host whose agent cannot take secret files, stacks without
> bindings behave as before and a bound stack's operations fail closed.

## Operator model

Dill reads secret files on the target and never contacts a secret provider.
Each granted secret is one file:

```
/var/lib/dill/secrets/<stack>/<name>
```

That is the path on Brine's own machine. A paired host keeps its files in its
agent's folder. Both are on disk, unencrypted, so that services start after a
reboot even when Brine or the provider is not up yet. Root and each file's owner
can read them. Leave the folder out of your backups. A secret you revoke at the
provider stays in its file until the next operation or until you remove it.
[Files in memory](#files-in-memory) is the alternative.

A file is **managed** when Dill's writer created it, and **external** otherwise.
Brine binds a secret name to a provider reference and writes that file. A name
without a binding is external: Brine never writes, replaces or removes it.

### Providers

Bindings use the Vault KV v2 and Infisical connections in the operator policy,
a JSON file passed with `--secret-providers <absolute-path>`. Brine reads it at
startup and does not start if it is refused; the error names the field or rule.
The option needs authentication to be on, and credential files can only be read
on Linux.

For Vault:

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

For Infisical, with a machine identity that uses Universal Auth:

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

One file can hold both: put them side by side under `connections`.

| Field | Meaning |
| --- | --- |
| `version`, `providers.version` | Both `1` |
| `connections.<name>` | The connection a binding picks. Letters, digits, `_`, `-` or `.`, not starting with `.`. It holds exactly one of `vault`, `infisical` and `files`; up to 256 connections |
| `endpoint` | An `https://` address with a host and at most a port: no path, query or user. Plain HTTP is refused, so a Vault `-dev` server without TLS cannot be used |
| `vault.mount` | The KV version 2 engine's mount |
| `vault.pathPrefix` | Required. A binding's path is read below it: the example's binding `web/db` is `kv/data/brine/web/db`, which the token must be allowed to read |
| `vault.tokenFile.path` | A file holding the token |
| `infisical.projectId`, `infisical.environment` | The project's ID and the environment's slug |
| `infisical.folder` | `/` or a folder. Bindings can name only this folder or ones below it |
| `infisical.clientIdFile.path`, `infisical.clientSecretFile.path` | Files holding the machine identity's client ID and client secret |

Any other field is refused. A third kind, `files`
(`{"sources": {"<name>": {"path": "..."}}}`), cannot be bound to a secret,
because Dill reads files directly.

**The policy file** has to be a regular file, not a symlink, with no group or
other permissions, and owned by the user Brine runs as (root in the container
image).

**Token and client credential files** are read at each use, so a renewed token
needs no restart. Each needs all of this, or the operation fails with `secret
acquisition denied`:

- a clean absolute path with no symlink anywhere in it;
- a regular file with one hard link, mode `0400` or `0600`, owned by root or by
  the user Brine runs as;
- every folder above it owned by root or that user, and not writable by group or
  others (a root-owned sticky folder such as `/tmp` will do);
- one line of printable ASCII without spaces, up to 8 KiB.

**A private CA:** Brine checks the provider's certificate against the system's
roots, with no option to skip that. For a certificate from your own CA, put the
CA's certificate (PEM) where the container can read it and set `SSL_CERT_FILE` to
it. With everything in one root-owned folder on the host:

```sh
docker run ... -v /etc/brine/providers:/etc/brine/providers:ro \
  -e SSL_CERT_FILE=/etc/brine/providers/ca.pem ... \
  brine ... --secret-providers /etc/brine/providers/policy.json
```

A managed binding may use any connection in the policy except a local file one.

### Bind a secret

Open the stack's **Variables** tab. The **Secrets** panel lists the secrets the
current source grants to services, whether Brine manages each, and the file
status Dill reports on this host. Add a binding with a connection and a
reference; values are never entered. Secret and stack names must match
`^[a-z][a-z0-9-]{0,62}$`.

### When files are written

Before Plan, Deploy, Start and Restart, including Git and webhook triggers,
Brine acquires every binding and then writes it. If an acquisition or write
fails, the operation does not start, and the error names only the secret and a
fixed reason. Removing a binding removes the managed file before the next
operation on each target that received it.

- **Owner and mode** come from the grant in the source. All grants of one name
  must agree on `uid`, `gid` and `mode` (`0400` or `0440`; the Pkl defaults are
  `0`, `0`, `0400`). Dill refuses a file whose owner or mode differs.
- **Paired hosts** need a host that can take secret files (a rootful engine
  without user-namespace remapping) and an agent paired with deploy access.
  Brine uploads the project, the host's agent says which files its services
  grant, with their owners and modes, and Brine sends the values over the
  agent's pinned connection before it asks for the plan or sends the request.
- **Start and restart**, on this machine or a paired host, take owners and modes
  from the project sent with them, as a deploy does.
- **Startup** rewrites the files Brine had written for local stacks. It never
  starts containers. Remote hosts are rewritten at their next operation.

Brine stores references, names, owners and modes in
`<data-dir>/managed-secrets/`, never values.

Deleting a stack does not delete its files. Local ones stay until you remove
them or the name is reused, when the next operation removes those Brine wrote
that the new stack does not bind. Remote files stay until the next operation on
that host or until you remove them.

## Check the Infisical provider

To rerun the provider's own check, run `BRINE_DISPOSABLE_DOCKER_CONTEXT=<dedicated-context> bash scripts/qualify-infisical.sh` from the Brine checkout. Use a disposable Linux Docker engine and Compose v2+; the script pulls public images and refuses the default engine. It starts a digest-pinned Infisical 0.167.16, PostgreSQL and Redis on a unique internal network with no published ports or host mounts, creates its own organization, project and viewer machine identity, runs `TestDisposableInfisical` in the same network namespace, then removes the Compose project and volumes. It accepts no existing provider URL or account.

The test exercises Universal Auth through a fixture TLS terminator, reads an exact pinned revision, tells a missing secret from a present one, revokes the client secret, then requires denial with no value returned. It qualifies the provider only, not a browser deploy.

## When an operation fails

For a stack on this machine, Brine's own agent names the secret files it cannot
use when it refuses, for example `db-password (missing)`, and the page shows
them. The deploy record keeps the outcome as reported, not the names.

### Remote hosts

After a failed preview, deploy, start or restart, Brine asks the target about
the files and names those it cannot use, for example `db-password (missing)`.
Manual preview and deploy show it on the page; Git and webhook runs, which
include every remote start and restart, write it to Brine's log. Start and
restart use the grants recorded by the last successful deploy to that host,
which Brine records for every stack when the host has the `secrets` grant. When
Brine cannot name a file, for instance with an older agent, run
`dill secrets status` on the target. The Secrets panel shows remote file status
as unknown.

## Rotate a value

Change the value at the provider, or the binding's version pin, then **Plan**.
Brine writes the new value before Plan, and Dill reads the file while it plans,
so the review lists the services that read it as changed. Nothing restarts
until you deploy that review. Without a new Plan and deploy, running containers
keep the value they started with.

## Use a file that is already on the host

A secret file that exists on the host needs no binding and no upload. Leave its
name unbound: the panel shows it as **External**, Brine writes, replaces and
removes nothing for it, and Dill reads the file as it is. It must match the
grant's owner and mode (see below); Plan names a file that does not, as
`db-password (owner_mismatch)`.

## When a binding cannot be used

A binding Brine cannot resolve, or cannot write, stops Plan before the host is
asked to plan anything. The page, the API (`409`, `plan was refused
(secrets_unavailable: db-password (secret not found))`) and the log name the
secret and a fixed reason, never a value. A secret the source grants that has
neither a binding nor a usable file is named by Dill as `db-password (missing)`,
and the API answers with the page's words for it, beside the code
(`up was refused (plan_refused). … db-password (missing). No operation was
started.`).

## External writers

Anything may write the files, as long as each is a regular file of 1 to 65536
bytes, not a symlink, with no group or other write bits and the owner and mode
of its grant. Do not bind a name that another writer owns: Dill refuses to
overwrite an external file, so the operation is blocked.

- Infisical Agent: set a template's `destination-path` to
  `/var/lib/dill/secrets/<stack>/<name>`.
- Vault Agent: set a template's `destination` to the same path, and `perms`,
  `user` and `group` to match the grant.

## Directory and Docker

`--secrets-dir` (default `/var/lib/dill/secrets`) sets the directory on the Brine
host. Brine passes it to local Dill. A remote agent has its own setting.

The container engine resolves bind sources on the host, so Dill, Brine and the
engine must see the same path. When Brine runs in a container, mount it at the
same location:

```sh
docker run ... -v /var/lib/dill/secrets:/var/lib/dill/secrets ...
```

The packaged systemd unit runs Brine as an ordinary user, which can neither write
nor read files owned by root, the default owner. Use the container install for
stacks with secrets.

### Files in memory

Give Brine a folder under `/run`, which is usually cleared on reboot, and mount
the same path when Brine runs in a container:

```sh
docker run ... -v /run/dill/secrets:/run/dill/secrets ... --secrets-dir /run/dill/secrets
```

The values are then never on disk, but the engine starts containers at boot
before Brine has written the files again. A service whose file is missing stays
stopped, also once the file is back: start it from its stack's page. Files you
place there yourself have to be placed again. The login of the provider is still
a file on Brine's disk.

Up to v0.32.0 this folder was the default. To change over, mount the new folder,
drop any `--secrets-dir`, and deploy each stack that has secrets once: its
containers are recreated with the new path.

Only rootful Docker and rootful Podman are supported by this contract. On a
rootless engine, or one that remaps user namespaces, Dill reports that it
cannot hold secret files. Brine then refuses Plan, Deploy, Start and Restart of
a stack that has bindings with "target does not support managed secrets", and
Dill refuses a stack whose source grants secrets with "Secret files need a
rootful engine without user-namespace remapping". Nothing is sent or started. A
binding can still be saved on such a host; it is never used there.
