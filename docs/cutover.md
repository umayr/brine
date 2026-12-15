# Compose-to-Dill cutover

`dill cutover` is a read-only report that says what stands between an existing
Compose deployment (for example a Portainer stack) and `dill up`. It never
creates, starts, stops, removes or pulls anything: it only inspects the
engine. Dill never adopts a container because its name or Compose labels
match; the operator removes the Compose containers explicitly, and the data
stays in the existing volumes.

## Recommended flow

1. **Import and pin.** Translate the Compose file and pin its named volumes:

   ```sh
   dill-import compose --compose-project shop --pin-volumes compose.yaml > compose.pkl
   ```

   `--compose-project` is the project name the stack was deployed under (for a
   Portainer stack, the stack name). It defaults to the file's top-level
   `name:`; `--pin-volumes` fails with a usage error when neither is present.
   Every Compose-managed named volume becomes
   `ownership = "external"; name = "<project>_<key>"` (or its explicit Compose
   `name:`), so Dill references the existing volume exactly and never replaces it
   with an empty one. `driver`, `driver_opts` and `labels` cannot be set on an
   external volume; they are dropped and the comment above the declaration says
   so. The names come from Compose's naming rule, not from the engine, so confirm
   them in the next step. Review the file and select the engine and stack name.

2. **Report.** Run the report against the engine that hosts the stack:

   ```sh
   dill -f compose.pkl cutover --compose-project shop
   dill -f compose.pkl cutover --compose-project shop --format json
   ```

   Accepts the usual `-f`, `-p/--project-name`, `--engine`, `--engine-socket`
   and `--env-file` flags. Repeat it until it ends with `Ready for cutover`.

3. **Back up** the volumes and bind-mounted paths. Dill does not back up data.

4. **Cutover window.** Through the stack's owner (for example Portainer) stop
   and remove the Compose containers. Keep the volumes: do not remove the stack
   with volumes, and do not run `compose down -v` or prune.

5. **Deploy.** Run `dill plan`, then `dill up`, and verify the application and
   its data.

6. **Rollback.** Redeploy the Compose stack from its owner. The volumes were
   never modified or removed (Dill retains external volumes), so the Compose
   containers find their data. Remove the Dill containers first with `dill down`
   if they hold ports the Compose stack needs.

## Run a parallel copy before cutover

A second Dill instance of the same stack can run beside the live one. For local operations Dill keeps no state, lock or journal file of its own: an instance is its project name plus what it owns in the engine. `test/integration/parallel_instance_test.go` runs one source as two projects on Docker and Podman and shows that containers, volumes and networks are disjoint, that `plan` and `down` of one never touch the other, and that Dill writes no file besides your own.

1. **Use a different project name.** Pass `-p copy` (or `--project-name`) on every command, including `down`. Resources are named `<project>_...` and labelled with it.
2. **Use different host ports.** Edit the copy's `published` ports (the importer rejects `$` in ports, but the Pkl accepts `read("env:PORT").toInt()`), or publish nothing.
3. **Do not share storage by accident.** Run the copy without `--pin-volumes`: a pinned external volume is the live data, and both stacks would write to it. A managed volume is created empty as `<project>_<key>`; restore a backup into it if needed.
4. **Do not share names.** A `containerName`, a fixed network `name` or an external network or volume is the same resource in both instances. Remove or rename fixed container names in the copy; share external networks only on purpose.
5. **Run with its own directory** if you also use `dill lock`, since `dill.lock` sits beside the configuration file. The qualified coordination layout (Linux Docker, opt-in) keeps journals under `--coordination-state-dir`; give each instance its own.
6. Run `dill -p copy -f copy.pkl plan`, `up`, test, then `dill -p copy -f copy.pkl down`. The live stack is not touched. Volumes of the copy are retained by `down`; remove them yourself.

## What the report checks

| Kind | Status | Meaning and action |
|---|---|---|
| `container` | ok | The effective container name (`containerName` or `<stack>_<service>`) is free or already managed by this stack and service. |
| `compose-container` | action | A container with a `com.docker.compose.project` label holds the name. Stop and remove it during the window; Dill will not adopt it. |
| `foreign-container` | action | Another container, not managed by this stack and not labelled by Compose, holds the name. |
| `volume` | ok or info | Present and usable, or will be created empty. An unlabelled existing volume under a plain declaration is reused as-is, as `dill up` does. |
| `missing-external-volume` | action | An external volume does not exist. Dill never creates it. |
| `volume-conflict` | action | A custom managed declaration (fixed name, driver or labels) found a volume without matching Dill labels; `dill up` would refuse it. |
| `unreferenced-compose-volume` | action | With `--compose-project P`: the volume `P_<key>` exists but the declaration for `<key>` resolves to a different name, so a new empty volume would be used. Pin the existing volume as external. |
| `network`, `missing-external-network`, `network-conflict` | ok, info or action | External networks must exist; a managed network name occupied by a network Dill does not own is refused. |
| `port-in-use` | action | A published host port (host IP, port, protocol) is bound by a running container that is not part of this stack. The holder and its Compose project are named. Dynamic ports are skipped. |
| `bind-check` | info | A bind source path to verify manually. The report has no host access and does not check the path. |

Text output groups items by resource type and ends with `Ready for cutover` or
`N action(s) required`. JSON output is
`{"ready": bool, "stack": "...", "items": [{"kind", "resource", "status", "detail", "action"}]}`
with `status` one of `ok`, `action` or `info`. The report never prints
environment values, label values or secrets.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Ready for cutover. |
| 3 | At least one action or blocker is required; the report was printed. |
| 2 | Invalid input (flags, format, project name, configuration). |
| 1 | Engine or other failure. With `--format json` a failure prints `{"error", "kind"}`. |

## Limits

The report is a point-in-time read; containers and volumes can change before
the window. Re-run it immediately before `dill up`. It lists running
containers' published ports only, cannot check bind paths, and does not inspect
images. Podman and Docker are both supported. Compose-created networks are not
referenced by name by the importer; check network names in `dill plan`.
See also the [importer compatibility notes](compose-import-compatibility.md#named-volumes).
