# Prepare a private service image before replacing a container

Use the existing image lock. Review the project, the exact registry/repository and the resolved `repository@sha256:…` for each selected service. A lock is an identity, not permission to download from a registry. Check the engine/socket, rootful or rootless identity and storage before granting registry access. Never pass credentials to Dill, a recipe, a Brine request or an untrusted remote socket.

1. Prepare each **reviewed digest**, not its tag. On Docker use `docker --host "$local_socket" --config "$trusted_config_dir" pull "$digest"`. On Podman run the native CLI under the same account and storage configuration as the selected local engine, using `podman pull --authfile "$trusted_authfile" "$digest"`. Use normal registry TLS verification. Client-managed login and credential helpers stay outside Dill.
2. Stop on any preparation error. Check every digest on the selected engine. Review the Dill plan against the same project and lock.
3. Run ordinary `dill up -f compose.pkl --pull never` against that engine. A create/recreate requiring a missing digest fails before orphan or service removal. No authenticated registry lookup occurs in this path. Do not override with `always`.
4. Keep the previous project and lock for recovery. This does not restore application data or roll back a failed replacement. Concurrent external deletion of prepared images is not coordinated; provide exclusive administration for the change window.

This procedure covers service images in ordinary local deployments, not authenticated remote broker requests, job images, builds, short-lived credential issuance or a new credential store. The disposable CI fixture uses a password-protected loopback registry with generated credentials, checks failed preparation leaves the prior container running, then verifies the replacement's image ID.
