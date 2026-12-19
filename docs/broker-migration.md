# Migrating off the secret broker

The secret broker has been removed. Stacks it registered stay refused on every ordinary path until the owner migrates them to managed secrets. Dill delivers managed secrets as secret files; see [secrets](secrets.md).

## What the owner does

Open the stack's **Variables** tab. A stack the broker still protects shows **Retired secret broker** with a review:

- each saved reference: name, connection ID and provider reference, never a value;
- Dill's own dry run of what removing the stack's containers would remove (volumes and images are kept);
- why the stack cannot be migrated, if it cannot.

To go ahead, type the exact stack name and confirm. The confirmation is bound to the review shown: if the references, the registration or Dill's removal list changed meanwhile, nothing is removed and the review must be reloaded. Only the owner's signed-in browser session can do this, with the usual CSRF check.

## What it does

1. Runs a reviewed `dill down` of this stack through Brine's local runner: plain down, with no secret files, recipe or broker call. Dill removes the stack's containers and keeps its volumes and images. Dill's label-only down may keep the stack network and exit with an error; Brine does not read Dill's exit status or text for that: it counts the containers as removed only when the engine lists no container of the stack. A failed engine read or an unknown outcome stops the migration.
2. Saves each reference as a managed binding for the stack.
3. Records the migration in `broker-migrated.json` in the data directory, tied to the broker's registration identity. The broker's own state is only read.

Nothing is deployed. Before the first deploy, the stack's source must grant the secrets as files (`secrets` with targets, `dill.secrets/1`); otherwise the deploy runs without them or is refused. Then deploy like any other stack.

## What is lost, and what stays refused

- The broker's older secret generations are not carried over and cannot be restored.
- A local file reference cannot be carried over; change the source to read it from a Vault or Infisical reference, then run the migration again, or remove the stack (below).
- Secret files need a rootful engine without user namespace remapping. On any other engine, or when the engine does not say, the review refuses and nothing is removed.
- A stack with more than one registration, one that deploys to a host, or one whose connection is not configured as a provider is refused with the reason.
- If the migration record cannot be read, every stack stays protected. A new registration for the same stack name is a different registration and is protected again.

If a step after the removal fails, the stack stays protected; run the migration again to finish it.

## Removing a stack instead

A stack that cannot be migrated, or that you no longer want, can be removed from the same Variables-tab review. **Remove the stack** uses the owner's browser session, the CSRF token, the review's digest and the typed stack name, and runs the same reviewed `dill down` through Brine's local runner, confirmed by reading the engine. It then records the stack's broker registrations as removed in `broker-migrated.json`, so they stop protecting the name, and deletes the stack from Brine as Delete does. Volumes and images are kept. If the record cannot be written, the stack is kept and you can run the removal again. Delete on the stack page stays disabled while the broker protects the stack, and `DELETE /api/stacks/{name}` answers 409 with code `broker_stack` and deletes nothing, with or without `remove_containers`.

## Flags

`--broker-policy` was renamed to `--secret-providers`; the old name is refused with a message naming the new one. The same file works: its `providers` section is used and any `registrations` or `targets` are ignored. `--init-broker-state` was removed. Keep the data directory's `broker-state` and `broker-protected` files: they are how Brine knows which stacks the broker registered, and Brine will not start if they exist but cannot be read.
