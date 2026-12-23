# Secret files

A secret is a file on the machine that runs the containers. Dill mounts it read-only into services, jobs and snapshot commands that are granted it, and never talks to a secret provider. Write the files with `dill secrets write`, through Brine, by hand, or with an agent such as Infisical Agent, Vault Agent or sops.

```pkl
config {
  name = "app"   // required: a lowercase letter, then up to 62 of a-z, 0-9, -
  secrets { new { name = "db-password" } }
  services {
    ["db"] {
      image = "postgres:17"
      secrets { new { name = "db-password"; target = "/run/secrets/db-password"; uid = 999; gid = 999 } }
      environment { ["POSTGRES_PASSWORD_FILE"] = "/run/secrets/db-password" }
    }
  }
}
```

## Commands

```sh
dill secrets requirements -f compose.pkl -p app
dill secrets status -f compose.pkl -p app
dill secrets write -p app --name db-password --uid 999 --gid 999 --mode 0400 < value
dill secrets remove -p app --name db-password
```

`-p` is required and must match the recipe's `name`. `--env-file` works with `requirements` and `status`. Each prints one JSON object with `"contract": "dill.secrets/1"`, never a value or digest. `requirements` and `status` list `secrets` as `{name,uid,gid,mode}`; `status` adds `path`, `managed` and `status`. `write` and `remove` print `status`: `written`, `removed` or `absent`. A refusal exits 1 with `{"error": "external" | "invalid_request" | "unavailable"}`; a usage error, such as `write` without `--uid`, `--gid` or `--mode`, says what is missing and exits 2.

Files written by `write` are **managed** (marked under `<stack>/.managed/`). Any other file is **external**, and `write` and `remove` refuse it. If `write` crashes between the file and the marker, delete the file by hand and write it again. Writing a file owned by another user needs root.

## Where files live

`<root>/<stack>/<name>`. The root is `--secrets-dir` or `DILL_SECRETS_DIR`, default `/var/lib/dill/secrets`. It must be absolute, clean and free of symlinks (`/var` is one on macOS). The engine and Dill must see the same path; if Dill runs in a container, mount the folder at that path.

- **Files are unencrypted on disk** so containers can start at boot. Root and each file's owner can read them. Leave the folder out of backups.
- To keep them in memory, use a folder under `/run`. It is empty after a reboot: a container whose file is missing stays stopped until you write it and start it again.

## A valid file

Every use requires: a regular file of 1 to 65536 bytes; no symlink anywhere on the path; no group or other write bits; owner and mode exactly as granted (defaults `0:0`, `0400`; Dill does not ignore these as Compose does); root and stack folders that only root or Dill's user can change.

`status` reports `present` or one of `missing`, `not_regular`, `symlink`, `empty`, `too_large`, `unsafe_mode`, `owner_mismatch`, `mode_mismatch`, `unreadable`, `unsafe_directory`, `conflicting_grants` (one name granted with different ownership or mode).

## Deploying

`up`, `plan`, `diff`, `start`, `restart` and `job` check every granted file first and fail as a whole:

```
SECRET_FILE_UNAVAILABLE: Secret files unavailable: db-password (missing), api-key (owner_mismatch).
```

A changed file recreates the services that grant it; `plan` shows `secret_files`, without values, when nothing else explains the recreation. `stop`, `down`, `rm`, `teardown`, `ps`, `status`, `logs` and `exec` work without the files.

## Limits

- The engine must be **rootful** without user-namespace remapping, else `SECRET_FILES_UNSUPPORTED`.
- `diagnostics`, `lock` and `cutover` refuse recipes that declare secrets. `catalog` accepts them and lists no secret.
- Stacks whose containers carry `dill.secret-enabled` or `dill.broker-*` labels are refused.
- Containers with secret files carry the label `dill.secret-files=1`.
