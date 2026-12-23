# Recipes

**Recipes** holds ready-made stacks (PostgreSQL, Redis, a web service) and
reusable Pkl building blocks for the editor.

A ready-made stack is created from a short form as `main.pkl` with its values in
`inputs.pkl`. It only creates, never replaces, and deploys nothing.

- Secrets are named, never typed in. Redis reads its password on standard input,
  so it must be one line.
- PostgreSQL and Redis have health checks, so a failed update is noticed and can
  be rolled back; the web service has none.
- The first deploy of a stack asks before it uses a volume already on the host
  under the name it would give one (`<stack>_<volume>`), such as one Compose
  left.
