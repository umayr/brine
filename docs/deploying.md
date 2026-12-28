# Deploying stacks

To stop, tear down or delete a stack, see [removing stacks](removing.md).

Every action on a stack is planned on the target, reviewed, then sent once. The
**target** is Brine's own host or a [paired host](hosts.md) (under the stack's name);
it is separate from the **source**, a workspace or [Git](git.md). The target
needs deploy access, and `engine` must match its engine (not checked for a
host that has not reported its engine since Brine started). Brine never falls
back to running `dill` or to its own host.

On the stack page an owner or a deployer, signed in with a browser, can plan,
apply and cancel; only an owner can **Unblock** a stack after an unknown outcome,
or move one. API tokens use [the API](api.md#actions).

## Start from a Compose file

**Stacks → New stack → Paste Compose** takes a pasted or chosen file of up to
1 MiB, and the stack's name.

- **Not running yet:** volumes are new and empty, except those marked
  `external`.
- **Running under Compose or Portainer:** give its project name. The recipe uses
  the existing volumes by their real names and never creates, changes or deletes
  them. If the file mounts relative paths such as `./data`, also give the full
  path on the target of the folder the Compose file is in.

A new stack keeps relative paths, in its
[own folder](stack-files.md#relative-bind-mounts); add the files the app reads
from there, such as a config file, to the stack. `${VAR}` becomes the variable
`VAR` of the Variables tab, which is [not for passwords](stack-files.md). Where
the file says nothing, the recipe says what Compose means:
[what converts differently](../dill/docs/move-from-compose.md#what-converts-differently).

If the file has `env_file`, **Convert** asks for each file: paste it or choose
it; one marked `required: false` may be left empty. **Create** then saves the
stack and those values as its variables, or nothing
([how they are read](../dill/docs/move-from-compose.md#env-files)).
**Variables are not secrets**: Brine keeps them unencrypted and in its backups,
and the containers' environment shows them. Where the app can read a password
from a file, use [secrets](secrets.md).

**Convert** stores and deploys nothing. It shows the recipe, ready to edit, and
above it only what you have to act on, such as a secret in plain text or a
variable to set. What it [left out](../dill/docs/move-from-compose.md#left-out)
and the other notes open behind one line. If it
cannot convert, it lists each problem with its line and what to do ([what is not converted](../dill/docs/move-from-compose.md#not-converted)).
**Create** saves the recipe, opens the stack's page and plans it, as every
other way to make a stack does. Where something is left to do first, such as
variables to set or an old app to stop, it plans nothing and the page says what
is next.

### Secrets in a Compose file

`secrets` are not converted. Remove them from the file, convert it, then declare
each in the recipe and grant it to its service. A name takes lowercase letters,
digits and `-`, so `api_key` becomes `api-key`.

```pkl
services {
  ["web"] {
    secrets { ["api-key"] {} }
  }
}
secrets { "api-key" }
```

Add those lines inside what the recipe already has. On the stack's **Variables**
tab, under **Secrets**, press **Set** and type the value. Plan refuses until it is there. The app reads `/run/secrets/api-key`; an
app that reads another path, or runs as another user, needs `target`, `uid` or
`gid` ([secrets](secrets.md)).

### A stack that runs

For a running stack, back up first, then either [**Take over**](#take-over) or
remove the old containers in Compose or Portainer **keeping the volumes**, and
Plan and Apply. Plan is refused while an old container still holds a service. If
the app then starts empty, the Compose folder was wrong: the data is still where
it was. See [Move from Compose](../dill/docs/move-from-compose.md)
for the checks and the way back.

**Quadlet files** go in the same box: choose or drop the `.container`, `.volume`,
`.network` and `.pod` files together. For a running app, give the folder they are
in on the target. The new stack's page gives the command that stops the units;
run it on the host before you plan
([Move Quadlet units](../dill/docs/move-from-quadlet.md)).

## Bring in a running app

For an app already running under Compose or Portainer, you do not need its file.
**Stacks → New stack → Bring in** lists what runs, and **Bring in** on an
app's line on **Containers** does the same for that app: the recipe is written
from its containers. It needs the owner, a host that allows
deploys. For [several apps](#several-apps-at-once), tick
them on New stack and press **Review**; for [part of one](#part-of-an-app), choose its
services on New stack.

- It writes what differs from each image's own settings. Existing volumes and
  folders are used by name and path, as they are.
- Environment values are saved as variables; the page shows only their names.
  Variables are [not for passwords](stack-files.md): the ones that look like a
  password, key or token are listed so you can move them to
  [secrets](secrets.md).
- What Dill cannot do is listed first, and what was left out is in the notes. Read
  both: **Create** is still offered.
- A recipe holds no file from the app's folder. A mounted folder stays where it
  is on the host.
- A container that a systemd unit runs cannot be brought in while it runs under
  that unit; Brine gives the command that disables it. Quadlet containers are not
  listed: [paste their files](#start-from-a-compose-file).

Creating the stack changes nothing on the host. Then:

1. Back up the volumes and folders.
2. **Plan**. It names the old containers and offers [**Take over**](#take-over).
3. Tick it, read the plan and **Apply**.
4. Check the app and its data.

### Take over

**Take over** stops the old containers and starts the stack's in their place. If
those are not healthy, or one without a health check ends or restarts within a
few seconds, the old ones come back.

It is offered for a service that has no container of the stack yet and is held
by one Dill did not make:

- one with the service's container name;
- one of the same service name or image that publishes the same port;
- one of the same Compose or systemd service name that writes the same volume, or
  the same folder outside the system's, at the same path in the container,
  whatever its image;
- one of the same image that writes a named volume of the service's, or nothing
  but the service's data. Another service of the same Compose app, such as a
  worker, is no second copy;
- one of the same service name in the Compose project of one of these.

Without **Take over**, Apply is refused while one of them runs, also from a
token, a webhook or auto-deploy. A stopped one with restart policy `always`
counts as running, since the engine starts it again: take it over, remove it or
change its policy (`docker update --restart no NAME`). The review shows each
container's service, image and data.

Apps share folders on purpose, so other writers of a service's data refuse
nothing. The plan's checks name them as unknown: any other writer of a named
volume of the service, one of another image that writes only the service's
data, and one of the same image that shares some folders. Folders are compared
after following the symlinks Dill can see, and a volume that is a host folder
counts as that folder.

- Images are pulled, and secrets and storage checked, before anything stops.
- The old containers stop one after another, are renamed
  `NAME.dill-taken-over` and have their restart policy switched off. Volumes and
  folders are used as they are; nothing is copied or removed.
- All of them go or none: one left running could write the same data.
- The old data has to be where it was: each volume or folder a container writes
  needs the same mount, at the same path, in its service.
- Each container gets its own stop time. All of them together have to fit in the
  deployment's timeout; one with no limit is refused.
- Not taken over: a container a systemd unit or Quadlet runs, one started with
  `--rm`, one with a restart policy on Podman before 5.1, which cannot change it,
  Brine's own, one that shares its network with a container that stays, and a
  service with a `beforeUp` or `afterUp` job.
- If the old ones come back, every container the take-over made is removed first,
  also of services the recipe adds. While one cannot be removed, no old one is
  started. Each old one that can start does, and the others are named.

Afterwards Overview says how many old containers are kept. **Remove** (owner)
removes those containers, never volumes, networks or images. Deleting the stack
names them and leaves them. To go back by hand,
press **Down** on the stack, which keeps the volumes, then for each old
container:

```sh
docker rename NAME.dill-taken-over NAME
docker update --restart unless-stopped NAME   # or the policy it had
docker start NAME
```

A take-over that was cut off, for example by a power cut, blocks the stack until
you [recover](going-back.md#recover) it. An old container that was removed since
is left out.

### Several apps at once

The review lists up to 20 apps of one host: the stack's name, which you can
change, what blocks it, what to know, and its recipe. **Make N stacks** makes
those that are not blocked, each on its own, and says what became of each. One
that fails does not undo the others, and one whose containers changed since the
review is not made. Open each new stack for the steps above.

To change a recipe before the stack is made, or to choose services, open the app
on its own from the review.

### Part of an app

Untick the services that are not for this stack. The page then lists what the
chosen ones share with containers outside the stack:

- **A network or volume** is used under its existing name, as external. Nothing is
  copied or renamed. Compose made it, so Brine never deletes it, and neither
  should `docker compose down` while something uses it.
- **`depends_on`** a service left behind is dropped.
- **`network_mode: service:`, `volumes_from`, links**, or a shared `pid` or `ipc`
  cannot be split: choose both services or neither.

Services left behind keep running, and no plan, deploy or removal of the new stack
touches them. Stop only the services that moved,
`docker compose -p NAME stop SERVICE…`, and take them out of the Compose file, or
the next `docker compose up` starts them again. Bring in the rest later the same
way, as another stack.

If the stack has the app's name, its first Apply also asks about
[volumes](#existing-volumes-and-containers) that only a service left behind uses,
since they are named for the app. Confirming does nothing to them.

### What these stacks start with

**Settings → General → Stacks made from running apps** holds whether an automatic deploy that
fails is [rolled back](going-back.md#rollback) (on) and an
[update rule](#updates-by-themselves) (off: nothing changes by itself). The review
shows the same choice, and changes there are for those stacks only.

## Plan and apply

1. **Plan** uploads the project and asks Dill on the target for a plan. Nothing
   changes. For Git that is the tracked files plus `.pkl` files made in the
   editor and not yet pushed; other files in the checkout are never read.
2. Read the review: what changes, the preflight checks and any warnings.
3. **Apply to …** sends it. The plan folds away, still there to read, and the
   progress and then the result take its place. Escape closes a plan.

A stack action that could do nothing is off and says why: Start when every
container runs, Start, Stop, Restart and Down when the stack has none, and Update
when it was never deployed either. When its state is not known, all are on.

**changes not deployed**, on the dashboard and Stacks, and **Changes not
deployed**, on the stack's page, mean the saved source is not what the last
successful deploy ran. (**not deployed** means that the stack has no containers
and nothing was ever sent.) Putting the files back as they were takes it away, and so does a plan of
the whole stack that finds nothing to change, such as after a new comment. Brine
makes that plan itself within moments of a change, once, and again after five
minutes if the host did not answer. It leaves source that an agent wrote to a
person's plan. Brine compares hashes: it reads a stack's files again after a
change made in Brine, and otherwise at most every five minutes. When it cannot read them, or
cannot list what the recipe [imports from its repository](git.md#files-that-stacks-share),
it says that this is unknown. It says nothing for a stack Brine has not deployed,
while a request is open, or for a Git stack last deployed before Brine kept this
hash.

A plan gives up, storing nothing, after 2 minutes without an answer from the
host, 10 minutes of upload, or 2 minutes waiting for another request on the
stack. If variables changed since the review, nothing is sent; plan again.

**Checks** show what Dill tested on the target, such as a free port or an
existing bind source, or that no running Compose copy of a service writes to the
same data. A failed check disables Apply; an unknown one only warns. A volume
that a Compose service of another name is writing to is a warning: it may be the
same service renamed, so stop it unless both are meant to share the volume.
An agent without checks shows **not checked**. An automatic deploy declined for a
check records `check_failed` and is not retried.

**Commands** of jobs and `snapshot` blocks are listed, folded, when they are not
what the host last deployed or ran, with the earlier one if it recorded it.
They show as written, like a service's `command`, so a variable used in one is
visible. A long one is cut.
`dill plan` prints them all, one line each.

A service that left the recipe (or was renamed) **keeps its container**. Tick
**Also remove** to remove it first; this never removes volumes and turns
[rollback](going-back.md#rollback) off for that deploy. Automatic deploys never
remove one.

### When something goes wrong

- The stack's **Overview** has one line for its last deploy, such as **Deploy
  failed, rolled back**, **Deploy failed, nothing changed** or **Deploy failed,
  web crashed**. Open it for the reason, the steps, the changes and the output.
  **What the host said** has the host's own words and codes. **History** keeps
  the same.
- A lost page connection does not stop a request. The line says **Connection
  lost, checking**, then what Dill's record says.
- **Cancel** asks Dill to stop. A service it has stopped is still replaced or
  started again; no other is touched. The request may keep running.
- **Outcome unknown** means Dill cannot tell what happened. The stack is
  blocked until you check the host, open the line and choose **Unblock**. The outcome stays unknown, and nothing is retried.
- A request the host has no record of can be refused for ever with **Mark as not
  received**, in the same place.
- The steps say what was checked, pulled, saved, replaced, started, waited for
  and put back, and when. A step whose end the host does not know says so.
- For a job that failed, or a container that ended or never became healthy, the
  request shows why, with the exit code, and the last 20 lines (4 KB at most) it
  wrote. The host reads them before it removes the container, so they are there
  after a rollback too, and leaves out the values Brine sent it and those of
  secret files. An app can still print other private data: only those who may
  read the stack's logs see them. The host keeps them in memory, until the
  stack's next request or the agent's restart, and Brine nowhere: not in
  history, the audit log or alerts.
- After a restart or lost link, Brine asks the host every 30 seconds what became
  of open requests. It never sends one again.

## A missing shared network

A plan of a recipe that names an external network the host does not have is
refused, with **Create network** ([shared networks](containers.md#shared-networks)).

## A container with its own address

A recipe can give a container an address in your home network, with a
[macvlan or ipvlan network](../dill/docs/networks.md#give-a-container-its-own-address-at-home),
or fix its address on a bridge network. Read the notes there first: the host
cannot reach a macvlan container, and nothing can tell whether another machine
already uses an address.

## Needs a second person

An owner turns this on for a stack, under its name, with **Change** beside
**Approval**. Whoever applies a plan must then not be whoever made it, owners
included: the review says **Approve**.

- It covers deploy, update, go back, recover, jobs, down, teardown, restore and
  accept data. A stack that has it on cannot be deleted.
- One person is one person: the local password, the old API token and the local
  owner's tokens are the local owner; someone's sign-in and tokens are them.
- A token may plan, never approve. `POST /up` answers `waiting_for_approval`
  and leaves the plan.
- A new plan replaces your own waiting one, never another person's. The review
  lists the others and shows each; discarding one is allowed only from a review
  that says whose it is, and the [audit log](audit-log.md) says so.
- Git auto-deploy and triggers plan and wait, one plan per commit. They never
  replace a person's waiting plan, and no person's waiting plan holds them up:
  both wait. The plan shows on the stack and in Needs attention, and
  `deploy.waiting_for_approval` is [sent](webhooks.md).
- A plan made with a token was read by nobody, so it counts as an automatic one;
  the token's holder cannot approve it either.
- An automatic plan, or a token's, can be approved by anyone who has not changed what it reads since
  the last deploy that was approved and succeeded: the stack's files, its
  variables, the global variables (they count on every stack), secret bindings and
  typed secret values,
  target or backup job, or a pull they asked for. So editing and then firing a
  trigger is not two people. A pull that Brine makes adds and removes nobody.
  A deploy of an earlier version or of some services ends nothing. The review
  names who changed it; if that cannot be read, nothing is approved. A plan a
  person makes on a page can be approved by any other person, whoever changed
  what it reads.
- Brine keeps who made each stack. If that cannot be saved, making the stack
  fails and it is taken back, on a page and over the API alike.
- What is applied is exactly what was reviewed. A file, variable or secret
  binding changed since, or a changed host, means planning again. A secret's
  value changing at its provider does not. A plan expires after 7 days.
- A scheduled or asked-for backup runs only while the stack's files, variables
  and secret bindings are those of its last deploy, and that deploy succeeded and was
  approved (or was sent before the setting was turned on), and the job is the
  one that was the backup job when that deploy was planned: the review names it,
  and naming another before the approval means planning again. Otherwise it is
  skipped and says so.
- Turning it off asks for what making a token asks. The stack says who turned it
  off and when, and a plan that was waiting cannot be applied.

It does not protect against:

- Stop, start, restart and container actions, which stay free. A restart or
  start evaluates the current recipe and its secret bindings again and writes
  its secret files: a changed binding or secret reaches running containers on
  one person's say. Planning a deploy already writes them to the host.
- An owner turning it off, or anyone who controls Brine's machine or the host.
- Who wrote the change. It checks who planned, and for an automatic plan who
  changed things in Brine.
- A Git commit's author, which is not checked: someone who pushes a commit and
  changes nothing in Brine can approve the plan of it. The review says so.
- One human with both the local password and a provider account.

## Private registries

Save a login under **Settings → Registries**: the address as images name it
(`ghcr.io`, `registry.example.com:5000`, `docker.io`), a user name, a password or
token, and the hosts that may use it. Only an owner can. It is never shown again.

- Deploys, updates and update checks use it for images of exactly that registry.
  The review says "with the saved login for ghcr.io". On Podman, `nginx` or
  `docker.io` alone names no registry, so write `docker.io/library/nginx`.
- Before it pulls, the host asks each registry once. It sends the login over
  HTTPS only, to the registry and to the token service that names. If the
  registry has no HTTPS, names a token service that uses http, or sends the login
  on, the deploy ends with "The login for … was not sent", before any change.
- The engine then asks the registry by itself. A registry that answers it
  differently is not caught, so save logins only for registries you trust.
- The host must trust the registry's certificate, also where the engine has its
  own setting for it. A token service at a private IP address cannot be asked by
  **Test**, a deploy with a saved login or an update check. For such a registry,
  save no login and log in on the host.
- An address such as `localhost:5000` or `registry:5000` is another registry on
  each host, so you choose the hosts for it.
- It goes to the target with each request that needs it, and is kept there
  nowhere. If a deploy is cut off, plan and apply again.
- Where Brine has no login for a registry, one the host has works as before.
- **Test** tries it from a host you choose: it works, is refused, or the
  registry could not be asked.
- A refused pull names the registry and says whether a saved login was used.
- Logins are in `<data-dir>/registry-logins.json`, owner only. **Backups contain
  them.**

## Update images

**Update** pulls first, then reviews.

1. Brine lists the images the update uses. **Pull images** pulls them on the
   target. For a registry with no saved login, other than Docker Hub, you can give
   a user name and password or token, used for those pulls only and never stored
   or logged.
2. The review pulls nothing more and shows old and new image IDs. If a tag moved
   on the host since, Dill refuses; update again.

A failed or unconfirmed pull stops the update and names the image. **Pulled
images stay on the host** if you cancel. A successful update is a deploy.

- Services with `pullPolicy = "never"` are not pulled; digest-pinned images do
  not change.
- A service that sets `platform` on an agent that cannot pull for it: nothing is
  pulled first, every image is pulled on apply, and the plan cannot show newer
  ones. If another service is `pullPolicy = "never"`, the update is refused, as
  is one needing a registry login at apply: pull on the host, then deploy.
- A job with `pullPolicy = "always"` is pulled when it runs; the review does not
  show its image change.
- Update needs an agent that reports each service's image and pull policy.

## Newer images

Brine says when the registry has another image under a service's tag than the one
that runs: on the stack list and stack page, in
`GET /api/stacks/{host}/{name}/updates` and on [/metrics](metrics.md). Act on it with
**Update**. Nothing is pulled or deployed by the check. The Dashboard and the
stack's page say **image update waiting**; **Review** on the stack's page plans
the update.

- Deployed stacks are checked every six hours or so, again after a deploy, and
  with **Check now**. **Settings → Updates** turns the background checks off. A
  registry that does not answer is left alone for longer each time.
- The stack's host asks the registry itself, from the agent, with the
  [saved login](#private-registries), or else those in the agent's Docker
  `config.json` or containers `auth.json`. Engine settings such as mirrors or
  insecure registries are not used.
- A saved login that is refused is not tried again in the background for a day, or
  until you save it again. **Check now** tries it once.
- A check is a `HEAD` request, which Docker Hub does not count as a pull. When a
  multi-platform tag has moved, up to three manifests are read once, to see
  whether this platform's image changed; those do count.
- A recipe that pins `name:tag@sha256:…` is compared too. When the tag has moved
  Update will not fetch it, and Brine says **newer image, held by the recipe**:
  edit the digest in the recipe to the one shown in the container's row.
- **Cannot tell**, with the reason: a digest without a tag or a locally built
  image, pull policy `never`, a registry that needs a login (Docker Hub says that of a repository it does not
  have, too) or does not answer. **Not
  known**: not checked yet, or the host's agent is read-only. Neither
  means up to date.

## Later versions

For a tag that is a version, the container's row on the Overview also says when
the registry has a later one (11.4 → 11.5). The row opens to at most the
newest **patch**, **minor** and **major** step. The same check, setting and host
are used, but a repository's tags are listed only once a day for each image on a
host, or with **Check now**.

- Only tags of the same shape are compared: the same `v` or `version-` prefix,
  the same number of parts and the same suffix. `16-alpine` is compared with
  `17-alpine`, never `17.2`; `-alpine3.19` never with `-alpine3.20`; a release
  never with its `-rc1`. The numbers in `-ls245`, `-r2` or `-rc1` count up.
- **Cannot tell**: dates, commit hashes, other tags with a number that are not of
  this form (`17rc1`), and a repository with more than 50,000 tags. Nothing is
  said of `latest`, `stable` and other tags without a number.
- **Release notes** links to the releases page of the image's
  `org.opencontainers.image.source` label (GitHub, GitLab, Codeberg), else to
  that address. Brine does not open it.
- **Change version** (owner) edits the image in the recipe, saves it and opens
  the plan. Nothing is deployed until you apply it. A pinned digest is replaced
  by the new tag's. It writes only when the image is one string, assigned once in
  the stack's Pkl files; otherwise, and for a stack from Git, it shows what to
  change and where. A repository that allows [changes from
  Brine](git.md#changes-from-brine) gets it as a pending change instead.
- A read-only agent cannot list tags, and the page says so.
- Tags are listed with the [saved login](#private-registries) of the image's
  registry, as the update check reads it.
- An [alert](alerts.md) can tell you of each later version once. It is off until
  you tick **A later version exists**.

## Updates by themselves

Off for every stack. An owner turns it on for one stack under its name, with
**Change** beside **Updates**, in a browser session: which steps (**same tag**,
**patch**, **minor**), which days, and from when until when in a named time
zone. A major version is never made by itself. **What its tags can take** there
lists it for each service, by the number of its parts: `1.4.2` patch and minor,
`17.2` minor only, and `17` or `latest` only a newer image of the same tag.
Below 1.0, a minor step may break the app. It needs [webhooks](webhooks.md) on, and
[background checks](#newer-images) on. A
[group](groups.md#update-rule-of-a-group) can give its stacks a rule.

### Waiting before a new version

A rule can wait some days before it takes a new version, so that one withdrawn
the next day is not taken. **Settings → Updates** holds the default (0, no wait,
until you set it; 3 is a good start), up to 30. A rule's own **Wait, in days**
overrides it; empty means as in Settings.

- A version's age counts from when Brine **first saw** it, not from its release.
  Every check records that, also while no rule waits. A newly connected stack's
  first versions therefore wait the full time; **Update now** takes one at once.
- A tag that moves starts the wait again. While a newer version waits, the rule
  takes the newest one that has waited, among those Brine has seen offered for
  that step. Tags are listed once a day, so this can be a day late.
- The rule's line on the stack page lists what waits and until when, with
  **Update now**, which is the usual update or **Change version**, with its
  review. `GET .../update-rule` lists the same.
- Of the same tags, a waiting rule pulls only the images that have waited, not
  those of jobs.
- Just before a waited update, the registry is asked once more whether the tag
  still has that image. If it has moved, the update is left. With no answer it is
  tried again, like an update of a busy host.

Only a rule that waits asks more of a registry, and only `HEAD` requests: up to
three earlier tags when tags are listed, once a day, and one per image for an
update about to be made.

Inside those hours Brine makes the updates its check has already found, one stack
at a time on each host. Each is the stack's ordinary update: it saves data first
when the recipe says how, follows the stack's
[automatic rollback](going-back.md#automatic-deploys) setting, and is in History
under the rule's name.

- **Same tag** changes no file. What depends on an updated service is recreated
  with it.
- **Patch** and **minor** put the later tag in the recipe, as **Change version**
  does, one service at a time. The plan is made first, and the file is written
  only when the plan changes nothing but that service's image and container.
- After a failed update that left the old containers running, the recipe goes
  back too. An image that failed is not tried again by itself on that stack.
- An update that succeeds [deletes expired snapshots](snapshots.md#deleting-expired-snapshots)
  without review, as the recipe's limit says. Several updates in a row can push out
  a copy you still want: raise the limit if so.
- Each update is tried once in a window. One that has not started when the window
  ends waits for the next; one under way is not cut off. While the host is busy,
  offline or not ready, it is tried again after 1, 2, 4 minutes and so on, for
  about two hours.

A stack that is stopped, or has no containers, is left as it is. **History** says
so, with no alert.

It stops for a person, and says why in **History** and in one
[alert](alerts.md), when:

- the stack needs a second person, or its files come from Git or a connected
  repository: make the change there. No rule can be set for these;
- the stack holds changes that are not deployed, an earlier request has no
  confirmed outcome, its last deploy failed, or it was taken back to an earlier
  one;
- the check cannot tell whether one of its images is newer. A digest without a
  tag and pull policy `never` are left out instead;
- the stack file does not write the image as one string used by that service alone;
- the plan holds more than the update;
- the stack asks for rollback, and the update cannot be rolled back.

A rule that does not wait asks no registry anything. In its hours it reads Brine's own records once
a minute, for 20 stacks too; an update costs what pressing **Update** does.

## Jobs

**Run job** plans and runs one of the recipe's jobs, with the jobs before it
(`afterJobs`). Manual jobs that must already have succeeded are named, not run.
A job run is in History but is not a deploy.

An exit that is not known stays **unknown** and blocks the stack until you choose
**Unblock**. The next run is refused until you choose **Plan a retry**; the
job may already have run. Brine never retries by itself. A manual job named in
`beforeUp` must have succeeded before that deploy.

## Existing volumes and containers

The first deploy, update or job of a stack Brine has not deployed asks you to
**take over** what is already there:

- On a paired host: containers, and volumes labelled for the stack's name or
  named `<stack>_<volume>`.
- On Brine's own host: only such volumes, and only for a stack with no containers
  and no earlier deploy or request on record. A volume that a deploy or job made
  before it failed, labelled by Dill for the stack, is not asked about.

The new stack **uses those volumes with their data**. To start empty, remove or
rename them on the host first. External volumes are not asked about. If volumes
cannot be read, Brine says so and asks anyway. Stacks using Dill's secret broker
are not taken over. Automatic deploys never confirm a take-over.

Over the API such a request is refused with
`409 take_over_needs_review: existing volumes app_data, app_logs`. Send it again
with exactly those names in [`"take_over_volumes"`](api.md#actions).
Containers with no volumes can only be confirmed on the page.

## Drift

The stack page says whether the target still runs the last successful deploy, by
asking Dill to plan that deploy again. Nothing is uploaded or written. When
nothing would change, it says nothing. On the Overview, each opening to the rest:

| Line | Meaning |
|---|---|
| Changed outside Brine | Something would change; resources and fields are named |
| Pulled image not deployed | Only an image tag moved on the host, and the containers run what was deployed |
| Not compared with the last deploy | Host unreachable or check refused |
| Changes not deployed | What you would send now differs from the last deploy |

Under the stack's name, beside **Compared**:

| Text | Meaning |
|---|---|
| Runs the restored image | The last deploy was a data restore |
| The last update was rolled back | Only the image tag it pulled differs |
| A secret file changed since the last deploy | Only secret files differ, in a stack where Brine writes at least one; Dill does not say which changed, or by whom |
| No: why | Variables or engine changed, files gone, a request is open, or after a stop |

It is checked when the page opens, under Live updates (at most every 30
seconds), and with **Refresh**.

## Brine's own host

Stacks here deploy through Brine's own agent, which keeps Dill's state in
`<data-dir>/local-agent`. Deploying needs a local `unix://` engine socket. If the
agent does not start, nothing here can deploy and Brine says why. When Brine
stops, running deploys get 150 seconds, then are cancelled; it exits within 200,
so set the [stop timeout](../README.md#docker).

## History

**History** lists the stack's requests with Dill's outcome, among the [versions of
its files](source-history.md). Brine keeps the 20
newest finished ones, plus open ones and those still needed for what runs or for
saved data. An unreadable record blocks deploys until fixed or removed.
**Activity** and **Attention** show failures and unknown results across stacks;
if records cannot be read, they say so. A record opens in place and says how its
outcome is known. Of webhook requests, the newest 200 are kept.

Each request is one line, which opens like the one on the Overview. Kept images
are counted, not listed. Only those who may deploy see the changes, as they show
values.

A deploy also says who started it and what it changed against the deploy before
it: each service's image, the Git commit or that files changed, and the names of
changed variables. A version number is shown where the image has an
`org.opencontainers.image.version` label.
