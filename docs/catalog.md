# Service catalog

`dill catalog` prints what a stack exposes, so that reverse proxies, uptime
monitors and DNS tooling can read the same facts Dill deploys from.

```
dill -f compose.pkl catalog [--format json]
```

It evaluates the configuration and prints one JSON object. It never opens an
engine, so it says what is declared, not what is running. Dill does not
configure any proxy, monitor or DNS server: **consumers own their
configuration** and decide what to do with each entry.

## Document

```json
{
  "version": "dill.catalog/1",
  "stack": "shop",
  "services": [
    {
      "name": "web",
      "image": "nginx:1.27",
      "hostname": "shop.example.internal",
      "networks": [{"network": "proxy", "aliases": ["shop", "shop-web"]}],
      "ports": [{"hostIp": "127.0.0.1", "published": 8443, "target": 443, "protocol": "tcp"}],
      "healthcheck": {"test": "exec", "intervalSeconds": 30, "timeoutSeconds": 0.5, "retries": 3},
      "labels": {"catalog.monitor.path": "/health"}
    }
  ]
}
```

| Field | Meaning |
| --- | --- |
| `version` | Always `dill.catalog/1` for this shape. |
| `stack` | The stack name Dill would use: `-p`, else `config.name`, else the name derived from the config file's path. |
| `services` | Every declared service, sorted by `name`. Jobs are not listed. |
| `name`, `image` | The service key and the image reference as written. `dill.lock` is not applied. |
| `hostname` | The declared container hostname. |
| `networks` | The declared attachments, sorted by `network`, with sorted `aliases`. `network` is the declaration name (`default` is the stack network), not the engine's network name. The service name, which managed networks also resolve, is not repeated as an alias. |
| `ports` | Published ports only, sorted by `target`, `protocol`, `published`, `hostIp`. No `hostIp` means none was declared (all addresses). `published: 0` is a port the engine chooses at run time. |
| `healthcheck` | `test` is `exec`, `shell` or `none`. `intervalSeconds`, `timeoutSeconds` and `retries` appear only when declared. |
| `labels` | Only labels whose key starts with `catalog.`, with key and value unchanged. |

A field that the configuration does not declare is absent. Dill does not fill in
engine or image defaults: a service without `healthcheck` may still have one from
its image, and a service without `ports` may use host networking.

## What is never included

The document has no field for environment values, secret names, bindings or
contents, commands, entrypoints, mounts, or other labels. Health check arguments
and scripts are left out as well, because they often carry credentials.
Changing only an environment value therefore leaves the catalog unchanged.

This covers fields, not values that you copy elsewhere. A value that your Pkl
puts into an image reference, hostname, alias or `catalog.` label is published,
so never put a secret in one. Evaluation errors on stderr can quote
configuration values, as for other commands.

Unlike the deployment commands, `catalog` also accepts a stack that declares
secrets.

## Labels

Mark a label for consumers by starting its key with `catalog.`:

```pkl
labels {
  ["catalog.monitor.path"] = "/health"
}
```

The keys after the prefix are yours; Dill gives them no meaning. Like any label,
they are also set on the container, and changing one recreates it.

## Versioning

`version` is `dill.catalog/<major>`. Consumers must check it first and **refuse a
major version they do not know**, without using any part of the document. A
later `dill.catalog/1` may add fields, so ignore fields you do not recognise.
Removing or renaming a field, or changing what one means, needs a new major
version.

A failed command prints nothing to stdout and exits non-zero (2 for invalid
input or usage, 1 otherwise). Keep your previous configuration in that case; do
not treat it as an empty stack.
