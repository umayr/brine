# Dill documentation

Start with the [README](../README.md).

## Using Dill

- [Recipe reference](recipe.md): every schema property
- [Commands](commands.md): commands, flags, engine selection, image pins, exit codes
- [Volumes and data](data.md): volumes, deletion, storage markers, snapshots and restore
- [Jobs](jobs.md): one-shot containers and their outcomes
- [Networks](networks.md): declared networks and shared namespaces
- [Secret files](secrets.md)
- [Move from Compose](move-from-compose.md): import, check, switch and roll back
- [Move Quadlet units](move-from-quadlet.md): the same for `.container` files
- [Failures and what to do](lifecycle-failures.md): failed updates, rollback, unknown outcomes
- [Docker and Podman differences](capabilities.md): rejected features, rootless limits, cancellation
- [Machine output](machine-output.md): JSON and exit codes for scripts
- [Service catalog](catalog.md): what a stack exposes, for proxies and monitors

## Contributing

- [Testing and conformance](conformance.md)
- [Config hash policy](config-hash-policy.md)
- [Schema release](schema-release.md)
