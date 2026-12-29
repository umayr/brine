# Brine documentation

Install and first stack: [README](../README.md). Dill: [its README](../dill/README.md).

## Use

- [Deploying stacks](deploying.md): plan, apply, update, private registries, jobs, take-over, drift.
- [Stopping and removing](removing.md): stop, down, teardown, delete, deleting data.
- [Going back](going-back.md): rollback, recover, earlier versions, restores.
- [The stack editor](editor.md): suggestions, help and checks as you type.
- [Stack files and variables](stack-files.md): variables, bound files, storage markers.
- [Versions of a stack's files](source-history.md): what changed, restore, clear.
- [Look into a stack's data](stack-data.md): volumes and folders, view, download.
- [Git stacks](git.md): credentials, pull, push, auto-deploy.
- [Snapshots and restore](snapshots.md): save data before an update.
- [Scheduled stack backups](stack-backups.md): save a stack's data, or run a job, daily or weekly.
- [Off-machine backups](offsite-backups.md): restic and rclone blocks.
- [Runs](runs.md): deploy, update, restart, stop, start or back up several stacks in order.
- [Groups](groups.md): stacks that belong together, with an order.
- [Secrets](secrets.md): Vault, Infisical and your own files.
- [Containers, images and console](containers.md): inventory, logs, API.
- [Recipes](recipes.md): ready-made stacks and building blocks.
- [App catalog](catalog.md): choose an app, fill in a form, get a stack.

## Operate

- [Other hosts](hosts.md): add, upgrade, move, remove, proxy.
- [Move a stack to another host](moving-a-stack.md): with its volumes and folders.
- [Command line](command-line.md): plan, apply, update, logs and runs from a script.
- [REST API](api.md): routes and request bodies.
- [Guide for coding agents](agents.md): how an agent writes a stack and hands it over.
- [Webhooks and schedules](webhooks.md): triggers, events, signatures.
- [Apps that come back by themselves](reliability.md): late storage, unhealthy apps.
- [Alerts](alerts.md): ntfy, Pushover, Discord, Slack, e-mail.
- [Upgrading Brine](upgrading.md): what to copy first, and how to go back.
- [Backing up Brine](control-plane-recovery.md): snapshots and restore.
- [Security](security.md): who reaches what, credentials, data folder.
- [Signing in](sign-in.md): a second factor, or a provider (OpenID Connect) and People.
- [Settings as a file](settings-file.md): keep Brine's settings in one Pkl file.
- [Audit log](audit-log.md): what is recorded.
- [Metrics](metrics.md): Prometheus page, alerts and host charts.
- [Known limits](known-limits.md): symptoms and fixes.

## Contribute

- [UI components](ui-components.md)
- [Dill tests in Brine](dill-integration-tests.md)
- [Full checks on one machine](full-checks.md)
- [Roadmap](../ROADMAP.md)
