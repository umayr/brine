# Migrating off the secret broker

The secret broker is being retired. Stacks it registered stay refused on every ordinary path until the owner migrates them to managed secrets. Dill delivers managed secrets as secret files; see [secrets](secrets.md).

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
- A local file reference cannot be carried over; change the source to read it from a Vault or Infisical reference, then run the migration again, or remove the stack.
- Secret files need a rootful engine without user namespace remapping. On any other engine, or when the engine does not say, the review refuses and nothing is removed.
- A stack with more than one registration, one that deploys to a host, or one whose connection is not configured as a provider is refused with the reason.
- If the migration record cannot be read, every stack stays protected. A new registration for the same stack name is a different registration and is protected again.

If a step after the removal fails, the stack stays protected; run the migration again to finish it.
