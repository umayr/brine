# Retired Alpha disposable and strict-secret entrypoints

The Alpha disposable-volume profile and strict file-secret operations were removed. Their flags and commands no longer exist, so they behave like any other unknown option or command (usage error, exit 2; in `operation` mode, `INVALID_ARGUMENTS`):

- `--alpha-disposable` on `up` and `operation`
- `--secret-bindings`, `--secret-target`, `--proof-file`, `--proof-key-file`
- `secrets check` and `secret-capabilities`, including the `dill.alpha-secrets/1` discovery and status output

`DILL_SECRET_POLICY` is no longer read. Setting it has no effect on Dill. An env file still may not set it.

The protections for secret history remain and fail closed:

- A configuration declaring secret requirements or grants is delivered only from [target secret files](secrets.md), and only after every granted file has been checked. Public core load, plan and deploy APIs, `diagnostics`, `lock`, `cutover` and `catalog` still reject it after evaluation. It is never treated as an ordinary stack.
- Containers carrying the `dill.secret-enabled` label, whatever its value, and unreadable or unknown stack members block direct start, restart, ordinary `up` and pruning. A configuration that declares secrets is refused for such a stack by every command. These checks read labels written by older builds and the broker; Dill never deletes that state.
- Removing the entrypoints does not remove containers, secret sources, or coordination state. Previously created resources require an independently authorized recovery procedure; this change does not provide one.

Central static-secret delivery uses the separate [broker contract](broker-secrets.md). Never use ordinary execution as a fallback for it.

Ordinary stacks and the ordinary operation and coordination interfaces remain available, subject to their existing guards. Regular Docker integration CI provisions a trusted native target and exercises the operation envelope, qualified coordination, named preflight, recovery, ownership and ordinary no-prune paths; regular Podman integration CI exercises the operation envelope and ordinary no-prune. These use synthetic fixtures despite their historical `alpha` names.
