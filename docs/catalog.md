# App catalog

**Stacks → New stack** shows the apps. Press one, fill in its short form and press
**Create and plan**: you get an ordinary stack with that recipe, its variables and
its secrets, and its plan. **Nothing is deployed** until you apply it. What the
form fills in by itself, such as the name and port, opens under the button. Only
an owner can use the catalog.

Built in: Actual Budget, Forgejo, FreshRSS, Homepage, Jellyfin, Linkding,
Mealie, Miniflux (with PostgreSQL), n8n, Paperless-ngx, Uptime Kuma and
Vaultwarden. Versions are fixed, data is in named volumes, every service has a
health check and none is privileged. Ports are published on all addresses. A new
stack of a built-in app amends the same schema version as any new stack; another
catalog's app keeps the version it is written with.

- **Secrets** are written to the host as [typed values](secrets.md#type-a-value)
  and never shown again. Where the form says so, leave a field empty and Brine
  makes the value up; it cannot show it or write it again, so a stack moved to
  another host needs new ones.
- Miniflux, Linkding and Paperless-ngx use secrets. They need a rootful engine
  without user-namespace remapping, sign-in, and a stack name of lowercase
  letters, digits and `-`. A host that cannot take secrets refuses them and no
  stack is made: the form says **Cannot store secrets**. If a write fails after the
  stack was made, its page names the secrets to type.
- A paired host must be connected: Brine asks which engine it has.
- A volume or secret file left by an earlier stack of the same name is found
  again. A new database password does not open an old database.

## A newer recipe

A stack keeps which app it was made from, and that app's recipe and inputs as
they were, with no value or secret. When the catalog's differ, the stack's
**Details** say **The catalog has a newer recipe for this app**, with
**Review**. Built-in apps change with a new Brine, added catalogs when you press
**Refresh**; apps have no version, so "newer" only means different. Nothing is
said of an app or catalog that is gone or to a stack that is now from Git, and
stacks made before Brine kept this are never told.

**Review** puts what the app changed onto the stack's entrypoint, line by line
(`git merge-file`). Where your edits and the app's overlap, you keep yours or take
the catalog's, and can then edit the result by hand. The page shows the
difference to your file, and asks new settings in the form. A value the stack
already has stays, also when the app's default changed.

- **Accept** saves the file, the new variables and secrets, and deploys nothing.
- **Skip until it changes** hides the offer.
- It is refused for a stack from Git, one whose entrypoint is gone, and one with
  [an agent's source](security.md#agents) nobody has applied.
- New secrets need the same host as making the stack does.

`GET /api/stacks/{name}/recipe` (owner) says whether there is one and what it
would change. Accepting needs a browser session.

## Other catalogs

**Settings → Catalogs** adds a Git repository by address and branch, with the
credential saved for its host under [Git](git.md#private-repositories). It is
cloned when added and when you press **Refresh**, never by itself. An app is a
folder at the top level holding the two files below; up to 100 apps a catalog,
10 catalogs. Its texts are shown as text, and its page says whose it is. No
recipe is evaluated until you make a stack from it, but **read it before you
deploy it**: it can ask for anything a recipe can, such as folders of the host.
Removing a catalog keeps the stacks made from it; they are offered nothing more.

## Write an app

`compose.pkl` is an ordinary [recipe](../dill/docs/recipe.md) that Dill can also
deploy by itself. It needs `config { name = "my-app" }`, which becomes the
stack's name, and may read only variables, written as
`read("env:BRINE_VAR_NAME")` or `read?(…) ?? "…"`, each named by an input.
`BRINE_VAR_ENGINE` is the exception: Brine sets it to `docker` or `podman`.

```pkl
engine = read?("env:BRINE_VAR_ENGINE") ?? "docker"
ports { new Port { target = 80; published = (read?("env:BRINE_VAR_PORT") ?? "8080").toInt() } }
```

`app.json`, at most 16 KiB, with no other keys:

```json
{
  "format": 1,
  "name": "Example",
  "about": "One line about it.",
  "website": "https://example.com",
  "inputs": [
    {"name": "port", "label": "Port", "type": "port", "variable": "PORT", "default": "8080", "required": true},
    {"name": "password", "label": "Password", "type": "secret", "secret": "password", "required": true}
  ]
}
```

An input has a `variable`, or a `secret` the recipe grants. `type` is `text`,
`number`, `port`, `folder` (a full path on the host), `address` (http or https),
`choice` (with `choices`), `yesno` (`"true"` or `"false"`) or `secret`. A secret
has no default; `"generate": true` lets Brine make it up, and only then may it be
not required. An optional variable left empty is not set.

`"icon"`, next to `name`, is optional: the name of one of the icons Brine carries
([list](../internal/web/static/vendor/icons.json)). Without it, or with a name
Brine does not have, the app shows its first letter. Brine never fetches a logo.

## Test the built-in apps

`python3 tests/catalog/run.py --docker-context NAME [app …]` really deploys each
app through a Brine on a disposable engine, stops and starts it, takes it down
and up, checks its data and removes it. It pulls several GB and is not part of
the pull request checks.
