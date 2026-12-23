# Brine roadmap

Brine makes self-hosted stacks manageable over time without a scheduler or
Kubernetes, for homelabs and small internal deployments. Dill owns deployment
semantics ([its roadmap](dill/ROADMAP.md)); Brine owns workspaces, Git, approval,
schedules, history, notifications and inventory. What exists today is in the
[documentation](docs/README.md). Work is tracked in
[issues](https://github.com/umayr/brine/issues).

## Planned

Nothing below is implemented as described.

- **Operations:** preflight as its own call with pass, fail, unknown or deferred
  results; an explicit prepare step; logs as an operation.
- **Approval:** bound to the revision, target and policy, so a changed Git
  revision invalidates it. Git auto-deploy is not bound to a reviewed candidate.
- **Typed configuration:** deployment bindings in Pkl (target, host resources,
  ports, provider references), and forms from a versioned recipe input contract,
  with the editor as the fallback.
- **Projects:** explicit, reviewable Pkl dependency resolution
  (`PklProject.deps.json` and lockfiles).
- **Recipes:** versioned catalogs anyone can host, pointing to immutable Pkl
  packages, showing source and version. Upgrades reviewed like any change.
- **Migration:** clearer recovery and diagnostics, coexistence with existing
  controllers, isolated trial deployments.
- **Later:** other accounts or external identity, enforced on the server;
  integrations through narrow, versioned contracts.

Guardrails for this work: unknown stays unknown; a disconnect never cancels or
reissues a deploy; no blind retry of jobs; no parallel dependency graph in Brine;
no secret values in Git, plans, logs or history.

## Not planned

- Kubernetes scheduling, high availability, automatic placement or failover,
  distributed storage.
- Provisioning VMs, LXC or hosts.
- A secrets vault or a backup engine.
- A mandatory central registry, a plugin marketplace, or recipe-installed
  executables.
- A second container reconciler or adapter in Brine.
- Adopting workloads by matching Compose names or labels.
- Unauthenticated engine TCP.
