# Git stacks

**Stacks → New stack → Clone Git** can clone a repository (branch, optional folder and
entrypoint, optionally read-only, which disables the editor and push). Git is the
**source**; where it runs is the [target](deploying.md).

Repositories are reached over `https`, `ssh` or a local path. `http`, `git` and
`ext::` are refused. A URL holding a password or token is refused.

If creating a stack times out or the response is lost, check whether the stack
exists before retrying. A crash can leave a staging folder to remove by hand.

## A repository with many stacks

**Stacks → New stack → Clone Git → Add every stack in a repository** connects a repository
once: address, branch, poll interval (default `5m`, minimum `1m`) and, if you
like, one folder to look in. It uses the [credential](#private-repositories)
saved for its host.

A folder is listed when it holds `compose.pkl` or `main.pkl` that `amends` Dill's
`dill.pkl`. The files are only read: no recipe is evaluated until you plan its
stack. A recipe that amends a module of your own, not `dill.pkl` itself, is not
listed. Links are not followed. At most 20,000 files and folders, 8 folders deep,
and 200 stacks are searched, and files over 256 KiB are not read; the page says
when something was left out.

Tick folders, name each, choose its host and press **Add ticked**. Nothing is
deployed and auto-deploy is off. An owner finds the repository's page again under
**Repositories** (on a phone, behind **More**). Then:

- The repository is fetched once per interval for all its stacks. A stack changes
  only when a file in its folder does, or one [it imports](#files-that-stacks-share),
  and deploys only if you turn auto-deploy on for it. A failed fetch is tried less often, down to once an hour.
- The stacks are **read-only**: change them in the repository, or
  [from Brine](#changes-from-brine). Each takes the repository's address and
  branch.
- A folder or recipe that goes away is listed as **gone**. Its stack keeps
  running, with the last files, and shows why.
- Poll interval and [submodules](#submodules) start as **Settings → Git** has them.
- If the branch's history is rewritten, nothing is taken until you press **Use
  the remote's version**, which turns auto-deploy off for its stacks.
- A repository is removed only when no stack uses it.

**Switch a workspace stack** to one of the folders on the same page. Brine shows
the difference first. Only the source changes: nothing is deployed, and the
workspace's files stay, unused, in the stack's folder under `<data-dir>/stacks/`.
There is no switching back.

Stacks made with their own address are not affected.

### Another address, branch or folder

**Address**, on the repository's page, changes the address, the branch, the folder
to look in and whether submodules are fetched. **Review** fetches the new place
beside the old one and shows, for each stack, whether its folder is there and what
differs, and which stacks would be new. Nothing has changed until **Change**, which
refuses if anything did since the review.

- A stack is looked for in the same folder below the new **Folder to look in**, and
  else in the folder it has.
- Stacks keep their name, variables, secrets, history, host and settings, and
  **nothing is deployed**. The review says of each stack which of these it is:
  - **Goes on as before**: its files there are exactly those it has, by name, content
    and mode, and so are its submodules' commits and the files it imports from outside
    its folder. Backups, schedules, update rule and
    auto-deploy go on as set, and auto-deploy does not send the same files again.
  - **Held until you apply its plan**: anything differs, cannot be compared or is
    gone, or the stack was held already. Auto-deploy, schedules, triggers, backups,
    jobs and the API are refused (`repository_moved`) until a person's **Apply** on the
    stack's page has succeeded. After that they go on as set.
- A stack whose recipe is not at the new place is kept as **gone**. What runs goes
  on, but it has no files, so it cannot be planned until the recipe is there.
- The change is refused as a whole, naming the stack and the reason, while one has a
  pending change, a request without a final answer or something else under way, or
  if its folder on Brine's machine holds a file that is not in the repository, such
  as a container's data.
- If Brine stops during the change, it is the old place, or Brine completes the new
  one when it starts. Until then the stacks cannot be planned.

The **poll interval** has a button of its own and needs no review.

### Changes from Brine

**Allow changes from Brine**, on the repository's page, is off until an owner
turns it on in the browser. The saved credential then needs write access.

The stack's Pkl files can then be edited in Brine, also by **Change version**. What
is typed is a **pending change**: plans, deploys and auto-deploy go on using the
repository's files. The stack's page says so and offers **Review**, which shows
the difference, a commit message and **Push**.

- The push is one commit of that stack's files on the connected branch, by the Git
  identity of Brine's user, or `Brine`. It is never forced and nothing is merged.
  The stack then takes the commit as after any fetch: auto-deploy deploys it if it
  is on, and nothing else does.
- If the repository changed one of the same files meanwhile, nothing is pushed.
  **Keep mine** puts yours in the place of the repository's; the push is still
  yours to press. Commits of other files do not matter.
- A refused push (a protected branch, a credential without write access) changes
  nothing and says why. If its end is unknown, the change cannot be edited or
  pushed until a check of the repository has shown whether the branch has the
  commit: **Check now**, or the next interval.
- Turning the setting off keeps a pending change, which can then only be
  discarded. Deleting the stack forgets it.
- Only `.pkl` files directly in the stack's folder can be changed. An
  agent's draft, an update rule and another entrypoint stay refused.

## Files that stacks share

A stack in a folder of its repository can import `.pkl` files from the rest of it
([more on such files, and templates](../dill/docs/recipe.md#files-that-recipes-share)):

```pkl
// shared/web.pkl
import "dill:schema"

function app(name: String, port: Int, inside: Int): schema.Service = new {
  image = name
  ports { ["web"] { target = inside; published = port } }
  environment { ["TZ"] = "America/Toronto" }
}
```

```pkl
// blog/compose.pkl
amends "dill:schema@0.45.0"
import "../shared/web.pkl"

name = "blog"
services {
  ["web"] = (web.app("ghost:6", 8080, 2368)) {
    environment { ["url"] = "https://blog.example.com" }
  }
}
```

- The files come from the stack's own commit, and go to its host with the stack's
  folder. The plan lists what the recipe imports.
- A change to a shared file is a change to each stack that imports it, and to no
  other: those show [changes not deployed](deploying.md), and auto-deploy deploys
  those that have it on.
- If what a stack imports cannot be listed, or it imports by a pattern (`import*`,
  `".../x.pkl"`), every new commit counts as a change to it.
- Only an `import` of a `.pkl` file that Git tracks works: not `read("../x")`, a
  link, a file of a submodule or another repository. Everything else a recipe
  names, such as a relative bind mount, is still in the stack's own folder.
- [Changes from Brine](#changes-from-brine) are to the stack's own folder. Change a
  shared file in the repository.
- A stack that is not from Git imports only from its own folder.

### Templates

A repository may hold one template and many short stacks
([example](../dill/examples/templates)). The template says `open module` and
`extends "dill:schema"`, and declares what differs as settings, such as
`hidden appImage: ImageReference`. A stack is then a few lines:

```pkl
amends "../shared/web.pkl"

name = "blog"
appImage = "ghost:6"
inside = 2368
```

- A recipe is found when it amends Dill's schema, or a file of the repository
  that reaches it through `amends` and `extends`. A template is not a stack.
- A commit that changes only a template changes every stack that uses it, as
  with any shared file.
- A variable that only the template reads is the stack's: its **Variables** tab
  lists it until it has a value.
- The editor completes a template's settings. An image that a shared file names
  is changed there: Brine says which file, and does not change it for one stack.

## Private repositories

Save a credential under **Settings → Git**: a user name and token for HTTPS, or
an SSH private key **without a passphrase** plus the server's host key (from
`ssh-keyscan`), whose fingerprint you confirm.

- A credential is used only for its host, also not after a redirect, and is never
  shown again. SSH with a saved key accepts only that host key and ignores the
  user's SSH configuration.
- Credentials are in `<data-dir>/git-credentials.json`, owner only. **Backups
  contain them.**

A [catalog of apps](catalog.md#other-catalogs) can be a repository too.

## Submodules

Off, unless **Fetch submodules** is ticked for the repository, or for a Git stack
with its own address. **Settings → Git** has the default for new ones. The page
lists each submodule beside the commit, with its own commit, and its files are part
of the stack like any other.

- A submodule may come from the repository's own host, and from the **Submodule
  hosts** in Settings → Git. Only `https` and `ssh` addresses without a password are
  taken; a redirect is refused, so give the address that the forge ends at.
- The credential saved for that host is used, never another's. Over `ssh` one has
  to be saved.
- If one cannot be fetched, the stacks whose folder holds it stay at their commit,
  and the page says which one and why. It is tried less often after each failure,
  down to once an hour; **Check now** and **Pull latest** try at once.
- One fetch takes at most 50 submodules, 3 deep, 20,000 files, 256 MiB and 3 minutes.
- Their hooks and filters never run, and Brine's user's Git configuration does not
  apply to them. They are read-only.
- A stack's own folder cannot be inside a submodule.

## Pull and push

- **Pull latest** keeps uncommitted edits, unless an incoming commit changes an
  edited file; then it names the files and changes nothing. A pull that would
  overwrite an untracked or ignored file is refused.
- **Push** commits changed and deleted tracked files and files made in
  the editor, listed first; other untracked and ignored files are left out. It
  commits nothing if the list holds a secret-looking name (`.env`, `.env.*`, `*.env`,
  `*.pem`, `*.key`, keystores, SSH private keys, `.htpasswd`, `.netrc`) or the
  remote refuses. It also pushes commits not yet pushed. If a push result is
  unknown, the checkout keeps the commit.
- **Use the remote's version** appears when history was rewritten, there are
  unpushed commits or the branch changed (pulls are then refused). It lists what
  would go, then replaces it. Replaced commits stay under
  `refs/brine/replaced/`; untracked and ignored files are untouched, and one in
  the way refuses it. It deploys nothing and **turns auto-deploy off**.
- Git LFS is not fetched, nor are submodules unless [that is on](#submodules). A
  stack folder that holds what was not fetched is not deployed.
- A pull stopped half way can leave Git lock files. The next pull removes them if
  no Git process of Brine remains, otherwise names the blocking file.

## Auto-deploy

Tick **Auto-deploy new commits** in **Git settings** on the stack page. Brine
pulls on the poll interval (default `5m`, minimum `1m`) and at once on a
[push webhook](webhooks.md#git-push-from-a-forge). Each new commit is deployed
once, without review, to the stack's target.

- A commit is sent **once**. After success or failure, nothing happens until a
  new commit or a manual deploy (a manual deploy of a commit counts).
- **Turned on again** after a go back or any deploy of another version, it deploys
  the branch's newest commit, also one that was sent before, as it does a new
  commit: once, with the same checks, approval and refusals. The switch names the
  commit beforehand. Nothing is sent if that commit was the last one deployed, or
  while a request of the stack has no known outcome.
- A refusal sends nothing, so it is tried again on the next pull. Cases needing a
  person (take-over, unknown data, a restore) never auto-deploy.
- If the host declined the request for a reason that passes (busy stack, engine
  or state unavailable, interrupted, review changed, or a pull that timed out),
  the same commit is sent again, up to three times in all. Never after an unknown
  outcome, a failed check or snapshot, or a refused login.
- Any uncommitted change stops the pull. Untracked files do not, unless a pull
  would overwrite one.
- **Last auto-deploy** shows the result: Succeeded, Failed, Refused (nothing
  sent) or Unknown, with commit and reason. **Waiting for a person** means that
  the branch's commit was sent before and another version was deployed since, as
  after a go back with auto-deploy left on; it names that version. To deploy the
  commit, turn auto-deploy off and on again, or deploy by hand. The stack list
  flags refused, failed or unknown. This is kept in memory and reads **None since
  Brine started** after a restart.
- [Rollback](going-back.md#automatic-deploys) follows the stack's setting.
  Expired snapshots are [deleted](snapshots.md#deleting-expired-snapshots)
  without review.
- If Brine's own agent did not start, auto-deploy on Brine's own host is paused.

## Git trust

Git runs as Brine's user, with its files, network and credentials. Client hooks
from `core.hooksPath` are suppressed, but this is **not a sandbox**: repository
or operator configuration (`core.fsmonitor`, credential and remote helpers, SSH
commands, filters, URLs) can run programs or read data. URLs may address local
paths and internal services, and Git errors reach the UI and API. **Use only
repositories, configuration and credentials you trust.**
