# Recipes

**Recipes** holds ready-made stacks (PostgreSQL, Redis, a web service) and your
reusable Pkl snippets for the editor. For whole apps, see the
[app catalog](catalog.md).

A ready-made stack is created from a short form as `main.pkl` plus `inputs.pkl`.
It never replaces anything and deploys nothing.

- A recipe names its secrets and does not ask for their values. Redis reads its password from standard input, so
  it must be one line.
- PostgreSQL and Redis have health checks, so a failed update can be rolled back;
  the web service has none.
- The first deploy asks before using an existing volume named
  `<stack>_<volume>`, such as one Compose left.

The snippet library is seeded only when `<data-dir>/recipes` does not exist;
deleted starters are not restored. A failed seed stops startup and leaves a
`.recipes-attempt-*` folder to inspect.
