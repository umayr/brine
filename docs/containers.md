# Containers, images and console

Routes for scripts are in the [API](api.md#containers-and-images).

## Containers

**Containers** lists and inspects containers, starts, stops and restarts them,
and streams logs. **Logs** on a row of a stack's Overview opens that
service's logs on the stack's Logs tab. A long image reference shows its digest cut short; hover, focus or tap
shows it whole, and copying it takes all of it.

A container that the engine restarted and that has not yet stayed up for two
minutes is **Restarting**, not Running, everywhere including the API. A crash
loop therefore reads the same on every load.

- A Dill-managed container's Start, Stop and Restart run Dill for its one service
  through the stack, and refuse if the stack or labels cannot be confirmed. An
  unconfirmed result is **unknown**.
- **Emergency stop** stops it directly in the engine, bypassing Dill. It is
  logged.
- Other containers are controlled directly.
- Logs keep at most 1,000 lines and 1 MiB. A live stream lasts 5 minutes; reload
  for more.
- With Docker, a container page shows live CPU, memory, network, health and
  restarts. Nothing is stored.
- **Bring into Brine**, on the group of an app that Compose or Portainer runs,
  [makes a stack from it](deploying.md#bring-in-a-running-app). Tick several and
  press **Review** to bring them in together.

## Address of a stack

The stack list shows where a stack answers. Say so in the recipe, with a
`brine.address` label on one of its services (adding it recreates that container
at the next deploy):

```pkl
labels {
  ["brine.address"] = "https://photos.example.com"
}
```

An `http` or `https` address, or a bare host name (opened with `https`). Anything
else, or one carrying a user name or password, is ignored. Without the label the
list shows the first published port.

## Images, networks and volumes

**Images** lists, pulls and removes (see [Disk usage](#disk-usage)). For a private registry, open **Private
registry credentials** in the pull dialog and give the registry host exactly as
written in the image, a user name and a password or token. Docker Hub and
implicit names are not accepted. The credential is used once, not saved. Use
trusted HTTPS.

**Networks & volumes** (under **More**) lists both, and makes and removes
[shared networks](#shared-networks). Volumes are only shown. "Unused" is only a
hint; there is no prune.

## Shared networks

A recipe can join a network that exists outside it, by naming it
[external](../dill/docs/recipe.md). **New network** makes one: pick the host and a
name. Under **More** are an IPv4 subnet, a gateway, **Internal** (no way out of
the host) and **IPv6**. It is a bridge network, labelled as made by Brine, and
containers on it find each other by name.

A subnet that overlaps another network, or a route of the host, is refused and
says which. Without one the engine picks, unless **Settings → General** has a
range: then the first free /24 of it is taken. To read the host's routes, an
agent that runs in a container starts a short-lived container on the host's
network, from its own image.

Whoever may deploy can make a network. An owner can remove one, when no
container, running or stopped, is attached to it and no stack on that host names
it. One that Brine did not make needs its name typed. The engine's own networks,
Brine's own and a stack's are never offered. The host checks again as it
removes, and refuses while a deploy runs or when it cannot tell.

A stack names a network here when its last deploy, or a plan since, showed it as
external.

When a **Plan** misses an external network, **Make this network** opens the same
form for that host and then plans again. Nothing makes one by itself: the recipe
is not changed, and automatic deploys never do it.

A host with an older agent says to update it.

## Disk usage

**Images → Disk usage** shows what takes up a host's disk: images, unused
images, stopped containers, volumes and build cache. It asks the engine only when
you open the view or press **Refresh**, which can take a while. What the engine
does not report reads **not reported** (Podman's build cache, for one).

An owner can remove unused images there. They are listed with their sizes, all
chosen except those no stack here ran; untick any and press **Remove chosen
images**. Images share layers, so a removal frees **up to** the sizes shown.
On Podman, an image built there can leave its build steps behind as images
without a name: they are listed at the next review.
Volumes, containers and build cache are only shown.

An image stays, with its reason, when:

- a container uses or mounts it, running or stopped (it is not listed at all);
- Dill named it: [kept images](going-back.md#kept-images);
- it is needed to restore data;
- a recipe of a stack names it (service, job or snapshot command), in the
  last deploy that succeeded or in any plan or attempt since;
- it is of a deploy Brine can go back to, one that failed or has no final
  answer, or a plan less than a day old.

Nothing is removable, and the page says why, when:

- the host cannot say what is kept, or a deploy is running;
- a stack with containers has not been planned or deployed since its host got
  this version: **Plan** it once;
- deploy records name a stack Brine does not have and did not delete. If it was
  deleted by an earlier release, delete `<data-dir>/host-deploys/<stack>`;
- a container has an image mounted by name: mount it by image ID instead.

A list serves one removal, for 15 minutes. What is kept is read again before
each image, and the host checks it by ID and without force: **removed**,
**still in use**, **kept** or **unknown**. The rest is left when a stack, plan or
deploy changed, or a deploy started, which waits only for the image being
removed. A pull or deploy since the list was read keeps them all. An image with
several names may need force, and then stays. The view shows the last removal
with its names.

A paired host with an older agent cannot report disk usage. A read-only agent
reports it and removes nothing.

## Other hosts

With paired hosts, **Containers**, **Images** and **Networks & volumes** group by
host, this one first; pick one in the host selector. A group says what is true:
**Disconnected** (count "—", never 0), **Engine unavailable**, **Not answering**
(no reply in 5 seconds, with Retry), **Stale** (dimmed rows with "Not updated since HH:MM"),
**Engine changed** and **Read-only**. A list a host could not give is
*unavailable*, not empty; "may be incomplete" marks partial container
attachments.

- A host container page shows details, logs (up to 1,000 lines) and, on Docker,
  usage. **Start, Stop and Restart** work on containers Dill does not manage, where
  the host allows deploy. A timeout or lost connection is **unknown**, read again
  and never retried.
- A managed container of a stack deployed to that host has Start, Stop (on the
  stack's Overview) and Restart through Dill. Any other managed container,
  including one with a secret-enabled label, offers only **Emergency stop**.
- Pull has a **Host** selector; read-only, offline and unknown-access hosts are
  disabled. Registry credentials go only to that host for that pull. A broken
  stream is unknown: Brine re-reads and does not retry. Image removal needs
  confirmation.
- Changes need a signed-in owner and are audited. The agent has the last word on
  access.
- Each host's page links to counts (a dash means unreadable, not zero).

Brine also reads every connected host's containers about once a minute. That
feeds **Attention** (hosts that are refused, disconnected or without an engine,
and stopped, unhealthy or restarting containers) and
[events](webhooks.md#outgoing-events). A read is used for 10 minutes; a host
without a current one is named, never counted as fine.

## Console

A shell in a running container (`bash`, or `sh`), as the container's user. **Off
by default**, set per machine:

- Brine's own host: `--console`;
- a host: tick **Allow consoles** in Add or Edit host and run the new command
  (needs deploy access).

Needs a browser sign-in and either HTTPS with `--secure-cookies` or plain HTTP on
a loopback address. A proxy must keep `Host` and `Origin`, allow WebSockets and
not log `Sec-WebSocket-Protocol`.

**Refused** for containers that are stopped, privileged, share a host namespace,
mount the engine socket (or a folder holding it), or have no shell. These checks
limit mistakes; a console can still change the container and read its secrets.

One console at a time on Brine and one per host. It closes after 30 idle minutes,
8 hours, 16 MiB of input or 512 MiB of output, on sign-out, or when Brine or the
agent stops. **Closing does not stop what you started.** Only who opened it, on
what, is recorded.

## Appearance and Live Updates

Both are under **Settings** and stored in your browser. **Appearance**: theme,
accent, table density. **Live Updates**: polling of the visible inventory, on by
default every 5 seconds (5, 10, 30, 60 or manual).
