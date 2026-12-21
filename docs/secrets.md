# Secrets from target files (`dill.secrets/1`)

A secret is a file on the machine that runs the containers. Dill reads it there, mounts it read-only into each service and [job](../README.md#mounts-and-secrets) that grants it, and never talks to a secret provider. Anything may write the files: `dill secrets write`, Brine through it, an operator, or an agent such as the Infisical Agent, Vault Agent or sops.

```pkl
config {
  name = "app"
  secrets { new { name = "db-password" } }
  services {
    ["db"] {
      image = "docker.io/library/postgres:17"
      secrets { new { name = "db-password"; target = "/run/secrets/db-password"; uid = 999; gid = 999 } }
      environment { ["POSTGRES_PASSWORD_FILE"] = "/run/secrets/db-password" }
    }
  }
}
```

The stack needs a `name`, and `-p` must not contradict it.

## Where files live

`<root>/<stack>/<name>`. The root is `--secrets-dir` (on `up`, `plan`, `diff`, `start`, `restart`, `job` and `secrets status|write|remove`) or `DILL_SECRETS_DIR`, and defaults to `/run/dill/secrets`. It must be an absolute, clean path without symlinks.

The engine resolves the mount source on its host, so Dill and the engine must see the same path. A container that runs Dill needs the directory mounted at that path, for example `-v /run/dill/secrets:/run/dill/secrets`. `/run` is usually a tmpfs: its contents do not survive a reboot and must be written again.

## A valid file

Every read requires all of:

- a regular file of 1 to 65536 bytes, reached without any symlink;
- no group or other write bits;
- owner uid and gid, and permission bits, equal to the grant (`mode` 0400 or 0440; defaults 0, 0, 0400). Unlike Compose, Dill does not ignore these, so set them to what the container process needs;
- a root and stack directory that only root or the user running Dill can change.

A file that fails reports one of `missing`, `not_regular`, `symlink`, `empty`, `too_large`, `unsafe_mode`, `owner_mismatch`, `mode_mismatch`, `unreadable`, `unsafe_directory` or, when services grant one name with different ownership or mode, `conflicting_grants`.

## Commands

All four print one JSON object with `"contract": "dill.secrets/1"`, never a value or a digest.

```
dill secrets requirements -f compose.pkl -p app
dill secrets status -f compose.pkl -p app
dill secrets write -p app --name db-password --uid 999 --gid 999 --mode 0400 < value
dill secrets remove -p app --name db-password
```

`write` creates the file atomically and records a marker under `<stack>/.managed/`, which makes it managed. A file without a marker is external: `write` and `remove` refuse it with `external`. A refusal exits 1 with `{"error": "external" | "invalid_request" | "unavailable"}`; a usage error exits 2.

The marker is recorded after the file. A crash between the two leaves a file Dill treats as external; delete it by hand and write it again.

Writing a file owned by another user needs root.

## Deploying

`up`, `plan`, `diff`, `start`, `restart`, `job`, and the agent's preview and managed operations check every granted file before they change anything. If one fails, the whole command fails:

```
SECRET_FILE_UNAVAILABLE: Secret files unavailable: db-password (missing), api-key (owner_mismatch).
```

Machine reports of the `operation` and `preflight` contracts say `SECRET_UNAVAILABLE` instead.

A changed file recreates the services that grant it. `plan` shows the difference as `secret_files`, without any value or digest. Adding or removing a grant is a mount change like any other.

`stop`, `down`, `rm`, `teardown`, `ps`, `status`, `logs`, `exec` and the other commands that create no container work without the files, as do the agent's stop and remove operations.

Containers with secret files carry the label `dill.secret-files=1`.

## Limits

- The engine must be rootful and must not remap user namespaces. Otherwise deployment fails with `SECRET_FILES_UNSUPPORTED`.
- Stacks managed by the [broker](broker-secrets.md) keep using it. The CLI recognises them by their containers' `dill.secret-enabled` and `dill.broker-*` labels and refuses them here. The host agent also refuses them from its deployment history.
- Machine reports of the `operation` and `preflight` contracts say only `SECRET_UNAVAILABLE`, because their error catalogs are frozen. To see which file is wrong, run `dill secrets status -f compose.pkl -p app` on the target, or ask the host agent with [`POST /v1/secrets/status`](host-agent-https.md#secret-files).
- A plan shows `secret_files` only when no other difference explains why the service is recreated.
- Saved prepared updates carry only images. Like any other setting beyond that, a configuration that declares secrets is refused (`SECRET_UNAVAILABLE`) when the update is captured and before anything changes; deploy it normally.
- `diagnostics`, `lock`, `cutover` and `catalog` do not accept configurations that declare secrets, and neither does the public Go `core` package.
