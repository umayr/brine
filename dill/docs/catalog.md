# Service catalog

For reverse proxies, uptime monitors and DNS tools: what a stack declares it exposes.

```sh
dill -f compose.pkl catalog
```

It evaluates the recipe and opens no engine, so it says what is declared, not what runs. Dill configures no proxy or monitor itself.

```json
{
  "version": "dill.catalog/1",
  "stack": "shop",
  "services": [{
    "name": "web",
    "image": "nginx:1.27",
    "hostname": "shop.example.com",
    "networks": [{"network": "proxy", "aliases": ["shop"]}],
    "ports": [{"hostIp": "127.0.0.1", "published": 8443, "target": 443, "protocol": "tcp"}],
    "healthcheck": {"test": "exec", "intervalSeconds": 30, "timeoutSeconds": 0.5, "retries": 3},
    "labels": {"catalog.monitor.path": "/health"}
  }]
}
```

- `services`: every declared service, sorted by name. No jobs.
- `image` is as written; `dill.lock` is not applied.
- `networks`: declared attachments (`default` is the stack network), without the service name as alias.
- `ports`: published only. No `hostIp` means all addresses; `published: 0` is chosen at run time.
- `healthcheck.test`: `exec`, `shell` or `none`. Its arguments are left out.
- `labels`: only keys starting with `catalog.`, unchanged. Dill gives them no meaning; like any label they are set on the container.
- Undeclared fields are absent: an image may still have its own health check.

Never included: environment values, secrets, commands, entrypoints, mounts, other labels. **Anything you put in an image reference, hostname, alias or `catalog.` label is published**, so no secrets there. Evaluation errors on stderr can quote values.

Check `version` first and reject an unknown major. Ignore unknown fields. A failed command prints nothing and exits 2 (invalid input) or 1.
