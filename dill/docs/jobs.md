# Jobs

A job is a one-shot container. It runs from a service's `beforeUp`, `afterUp`, `beforeDown` or `afterDown` hook, or by name (`dill job`, or Brine). Example: [`examples/lifecycle`](../examples/lifecycle/compose.pkl). Properties: [recipe reference](recipe.md#job).

```pkl
jobs {
  ["migrate"] {
    image = "postgres:17"
    command = List("sh", "-c", "psql -f /sql/schema.sql")
    trigger = "manual"
    timeout = 5.min
    mounts { new BindMount { source = "./sql"; target = "/sql"; readOnly = true } }
  }
}
services {
  ["app"] {
    image = "example.com/app:1"
    hooks { beforeUp { new UpHook { job = "migrate" } } }
  }
}
```

```sh
dill job migrate           # run it; dependsOn services must already be running
dill job migrate --retry   # after an unknown outcome
dill --timeout 1h job long # the whole command is otherwise limited to 5m
```

## Triggers

- `eachDeployment` (default): hooks run the job when their service is created or replaced.
- `manual`: runs only through `dill job`. A `beforeUp` or `afterJobs` entry naming it means "must have succeeded for this revision": otherwise `up` refuses before changing anything and names the command. Manual jobs cannot be used in other hooks. If the job needs services, start them first (`dill up db`), run it, then deploy the rest.

The revision covers image ID, entrypoint, command, environment, user, network, `capDrop`, `noNewPrivileges`, mounts and secret grants. It does not cover secret values or file contents, or `trigger`, `timeout`, `attempts`, `successExitCodes`, `pullPolicy`, `dependsOn` and `afterJobs`. If the image is not local, the requirement is not met; with `pullPolicy = "always"`, a newer remote image is noticed only after `dill job` pulls it.

`afterUp` jobs run after every service is ready. A failed `up` names the ones it skipped, and the next `up` does not run them for containers it keeps: run them with `dill job`.

## Outcomes

The engine keeps the record: each job's last container stays, stopped, as `dill-job-<hash>`. It is not listed by `ps`, `logs` or `plan`; read it with `docker logs` or `podman logs`.

| Last attempt | New attempt | Counts for a manual requirement | What to do |
|---|---|---|---|
| succeeded | allowed | yes, same revision | |
| failed, or finished on an older revision | allowed | no | Fix and run again |
| running (Ctrl-C, `--timeout` or lost connection leave it running) | refused | no | Wait, or `docker stop NAME` (then it is failed) |
| unknown (no exit code or labels), or created but never started | only with `--retry` | no | Check what it changed, fix, then `dill job NAME --retry` |

A job that exited successfully counts even if Dill was interrupted before seeing it. A timed-out job is stopped and failed; if the stop fails, it is unknown. `down`, `rm` and `teardown` without service names remove job containers and their records, those of a successful `down`'s own hooks included. A successful `up` without service names removes only those of jobs the recipe no longer has, and only if their last run exited 0; a failed one stays, for its log. A manual job that is taken out of the recipe and put back has to be run again. Two Dill processes are not locked against each other unless a [deploy agent](commands.md#sharing-a-host-with-a-deploy-agent) shares the host.

## Limits

- `up` checks each job it will run (image pulled, secret files, bind sources) before changing anything. Manual jobs it only requires are not checked. A `down` whose hook runs a job with secrets needs the secret files.
- Jobs have no left-behind-data check: a relative bind that resolves elsewhere than last time is not noticed.
- Brine runs hooks and jobs through Dill's `host` package, with the same rules.
