# Compose importer compatibility gaps

The importer is offline and fail-closed. It does not inspect images, engines or
the target environment. See the [Compose specification](https://compose-spec.github.io/compose-spec/spec.html)
for source semantics.

## Dependencies

| Compose `depends_on` | Generated Dill condition |
|---|---|
| Short list, or long form with `service_started` | `started`, even if the prerequisite declares a health check |
| `service_healthy` | `healthy`; requires an enabled, explicit health check in the project |
| `service_completed_successfully` | `completed`; requires a non-restarting service and a known zero exit |

Long entries must specify a condition. `required: false` emits an optional edge. A missing optional prerequisite warns; an observed failing application condition releases the optional consumer but `up` returns a partial failure. Ownership, inspection and global deadlines remain hard failures. Cycles (including optional edges) and duplicate edges are errors. Compose `restart: true` also applies to explicit lifecycle commands, not just a replacement in `up`; that broader mapping is rejected. The importer accepts an explicit healthcheck
`test` (shell string, `CMD` arguments, or one `CMD-SHELL` command), optional
positive `interval`, `timeout`, `start_period` and positive decimal `retries`.
It cannot verify image-only probes. Completion prerequisites must still use restart policy `"no"`. These are ordinary service edges, not lifecycle jobs or a new
checked remote execution contract.

With a valid project, ordinary `down`, `teardown`, `rm` and `stop` use
dependent-first order among targeted containers. Naming services never adds
unselected services to the removal. A failed dependent blocks its selected
prerequisites; unrelated branches may still be cleaned up. There are no known
edges for undeclared inventory or for label-only cleanup without a project.
Immutable-ID ownership checks, confirmation and data retention still apply.

## Named volumes

Only explicitly named, external volumes are imported: `volumes: {db: {external: true, name: existing-db}}`.
Mount `db:/data[:ro|rw]` or use `type: volume` with source, target and optional boolean `read_only`.
Check the exact engine volume in the plan. Dill does not infer a Compose project name, create a missing external volume, mark it managed, or delete it on down. Creation options, unnamed volumes, custom copy-up behavior and other mount flags are rejected.

## Networks

Service `networks:` as a list (`[back, shared]`) or a mapping (`back: {aliases: [db]}`; a null value means no aliases) maps to `networks = new Listing { new NetworkAttachment { ... } }`. Top-level `networks:` maps to `config.networks`:

| Compose | Generated Dill |
|---|---|
| `shared: {external: true}` | external network named `shared` |
| `shared: {external: true, name: lab-shared}` | external network, `engineName = "lab-shared"` |
| `back:`, `back: {}` or `back: {driver: bridge}` | managed bridge network (`<stack>_back`; Compose would use `<project>_back`) |
| `back: {name: authelia}` | managed network with `engineName = "authelia"` (fixed name, Dill ownership labels) |
| `back: {internal: true}` | managed network with `internal = true` |
| `default:` or `default: {}` | the implicit stack network; not emitted. `default` with any key (`external`, `name`, `driver`, `internal`, ...) is an error |

Every service reference must name a declared top-level network; `default` is always a valid reference and maps to the reserved attachment `network = "default"` (Dill's implicit stack network, engine name `<stack>`); a service that lists no `networks` joins that network as before. `network_mode: host` and `none` map to `networkMode` and are errors together with `ports` or `networks`. Aliases are explicit strings; the service name resolves on managed networks automatically and on external networks only if listed. `ipam`, `driver_opts`, `labels`, `attachable`, `enable_ipv6`, non-bridge drivers, `external` combined with `driver` or `internal`, per-network `ipv4_address`, `priority` and other attachment options, interpolation, and `networks` combined with `network_mode` are errors. Docker/Podman built-in networks (`bridge`, `host`, `none`) cannot be declared external. Compose project-name prefixing is not inferred: check the engine network names in `dill plan`.

## Service fields

Use non-empty argument lists for `command` and `entrypoint`; an entrypoint override requires an explicit command so image defaults cannot change its meaning. Shell-form strings and explicit empty overrides are not translated. String-to-string label mappings, string `user`, and `restart` values `no`, `always`, `on-failure`, and `unless-stopped` are supported. Retry counts are not. Quote numeric user IDs and label values.

Builds, interpolation, YAML aliases and anchors, unknown fields and other unsupported syntax
remain errors. Diagnostics intentionally omit input values; generated output
can contain secrets and should be protected accordingly.
