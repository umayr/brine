# Managed secrets

Brine can write the files that ordinary Dill deployments read as secrets. It
implements the `dill.secrets/1` contract.

> **Requires Dill 0.24.0 or later**, which the Brine image bundles. Remote
> hosts need an agent of that version too. With an older Dill, stacks without
> bindings behave as before and a bound stack's operations fail closed.

Stacks the retired secret broker registered stay refused: Brine writes no files
for them and refuses new bindings until the owner [migrates them](broker-migration.md).

## Operator model

Dill reads secret files on the target and never contacts a secret provider.
Each granted secret is one file:

```
/run/dill/secrets/<stack>/<name>
```

A file is **managed** when Dill's writer created it, and **external** otherwise.
Brine binds a secret name to a provider reference and writes that file. A name
without a binding is external: Brine never writes, replaces or removes it.

### Providers

Bindings use the Vault KV v2 and Infisical connections under `providers` in the
operator policy passed with `--secret-providers <absolute-private-file>`
(the old `--broker-policy` name is refused). The file is private, owner-only
JSON with `version` 1 and `providers` (Vault KV v2, Infisical or allowlisted
file connections). A leftover `registrations` or `targets` section from the
broker is ignored. Local file sources are not offered for bindings, because Dill
reads files directly. Providers need authentication, and their credential files
can only be read on Linux.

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
- **Remote hosts** must enable the agent's `secrets` grant, which needs the
  deployment credential. Brine stages the source, the target evaluates it for
  owners and modes, Brine writes the values over the pinned HTTPS session, and
  only then is the preview or apply requested. Brine never evaluates remote
  source on its own host.
- **Upgrade Brine before enabling the `secrets` grant.** Older Brine releases
  cannot read the capabilities of an agent with every grant enabled including
  `secrets`.
- **Remote start and restart** from a webhook reuse the owners and modes of the
  last successful deploy to that host. Without one they are refused.
- **A stack on a host's agent**, or on this machine's agent, takes owners and
  modes for start and restart from the project sent with them, as a deploy does.
  They do not count as a deploy, so they do not change the recorded grants.
- **Startup** rewrites the files Brine had written for local stacks, because
  `/run` is usually cleared on reboot. It skips protected stacks and never
  starts containers, so a container the
  engine restarts on boot can come up before its file exists. Remote hosts are
  rewritten at their next operation.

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

Prepared updates carry only images, so Brine refuses to prepare one for a stack
with bindings. Deploy the reviewed configuration instead.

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
neither a binding nor a usable file is named by Dill as `db-password (missing)`.

## External writers

Anything may write the files, as long as each is a regular file of 1 to 65536
bytes, not a symlink, with no group or other write bits and the owner and mode
of its grant. Do not bind a name that another writer owns: Dill refuses to
overwrite an external file, so the operation is blocked.

- Infisical Agent: set a template's `destination-path` to
  `/run/dill/secrets/<stack>/<name>`.
- Vault Agent: set a template's `destination` to the same path, and `perms`,
  `user` and `group` to match the grant.

## Directory and Docker

`--secrets-dir` (default `/run/dill/secrets`) sets the directory on the Brine
host. Brine passes it to local Dill. A remote agent has its own setting.

The container engine resolves bind sources on the host, so Dill, Brine and the
engine must see the same path. When Brine runs in a container, mount it at the
same location:

```sh
docker run ... -v /run/dill/secrets:/run/dill/secrets ...
```

Only rootful Docker and rootful Podman are supported by this contract. On a
rootless engine, or one that remaps user namespaces, Dill reports that it
cannot hold secret files. Brine then refuses Plan, Deploy, Start and Restart of
a stack that has bindings with "target does not support managed secrets", and
Dill refuses a stack whose source grants secrets with "Secret files need a
rootful engine without user-namespace remapping". Nothing is sent or started. A
binding can still be saved on such a host; it is never used there.
