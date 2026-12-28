# Containers, images and console

Routes for scripts are in the [API](api.md#containers-and-images).

## Containers

**Containers** lists containers by stack. What other tools run is under **Other
tools**, by Compose project; a container started on its own is a line of its own
there. A line opens with the engine's own status,
the image, the ports and a link to the container's page, which starts, stops and
restarts it and streams its [logs](#logs). Its name there opens the rest: networks,
mounts, labels and ID. A long image reference shows its digest cut short; hover, focus
or tap shows it whole, and copying it takes all of it.

A container that the engine restarted and that has not yet stayed up for two
minutes is **Restarting**, not Running, everywhere including the API. A crash
loop therefore reads the same on every load.

### Stopped, crashed or killed

Every page, alert and [run](runs.md#stopped-stacks) goes by one rule:

| How it ended | Shown as |
|---|---|
| Exit code 0 or 143 | Stopped |
| 137, and it was stopped | Stopped |
| 137, out of memory | Crashed |
| 137 otherwise | **Killed**: as wrong as a crash |
| Any other code, or dead | Crashed |
| The engine gives no code | Unknown |

137 is a killed program, which is also how a stop ends when the program ignores it.
It was stopped when Brine stopped its stack, when Podman says that someone stopped
it, or when Docker leaves it down although its restart policy is `always` or
`unless-stopped`: Docker starts such a container again after a crash. If the
engine cannot be asked, it stays **Killed**. See the
[limits](known-limits.md#stopped-or-killed).

Brine asks the engine once for each container that ended with 137, and again only
when it has run since: with 60 of them, 60 short reads on Podman and 120 on
Docker, then none. After a read that failed it waits a minute.

- A Dill-managed container's Start, Stop and Restart run Dill for its one service
  through the stack, and refuse if the stack or labels cannot be confirmed. An
  unconfirmed result is **unknown**.
- **Emergency stop** asks, then stops it directly in the engine, bypassing Dill. It is
  logged.
- Other containers are controlled directly. Stop and Restart give the program the
  time its container was made with (the engine's `--stop-timeout`, 10 seconds
  unless set) before the engine kills it.
- A container page shows live CPU (100% is one core), memory and network, as far as
  the engine reports them. Nothing is stored. Docker counts file cache and shared memory as
  memory, and Podman does not.
- **Bring in**, on the line of an app that Compose or Portainer runs,
  [makes a stack from it](deploying.md#bring-in-a-running-app). **New stack** brings in
  several together.

## Logs

A stack's **Logs** tab shows all its containers together, in the order of the
engine's times, each line named by its service (by its container where a service
has several). Press a service's name above the lines to hide or show it, or pick
one container under **Show**. **Logs** on a row of the Overview opens that
container alone. A container's own page shows its log in the same viewer.

Each open page holds one stream for each container it follows and lists the
host's containers every 5 seconds, less often after a failure. A container that
starts, restarts or is replaced while you watch joins by itself. One that cannot be read says so in its place. Following stops at the
newest line when you scroll up, and goes on when you scroll back down. A date
stands above the first line of each day, and above the first line when it is not
from today: your own day, or UTC's when times read UTC. It is not copied or saved.

Limits:

- At most 30 containers are followed at once on a host, for all open pages
  together. The rest are named; hide services to read them instead.
- The **tail** (100, 500 or 1,000 lines) is shared between the containers shown,
  at least 5 for each.
- A line is cut at 8 KiB. The page keeps 5,000 lines and 2 MiB.
- A browser that does not keep up gets the newest lines and is told how many
  were skipped.
- A line waits 300 ms for an earlier one from another container. One that comes
  later is shown where it arrives.
- A live stream lasts 5 minutes; reload for more.
- A stream that is cut says **reconnecting** and goes on by itself, from the
  newest line of each container: after 1 second, then less often, up to every 30
  seconds. A page in the background waits until you look at it. A quiet stream
  sends a sign of life every 20 seconds, so that a proxy keeps it open.
- Terminal colour codes and control characters are removed.

### Save to a file

**Save**, under **Options** on the Logs tab, saves the lines shown (as filtered), or the
last 15 minutes, hour or day, or a span you give, of the services you choose.
Each line has its UTC time, its service and its text. The last line starts with
`#` and says whether the file is whole.

A file of a span stops at 100 MB, takes at most 30 containers and 10 minutes,
and one is made at a time for each host. Only containers that exist now can be
read. Anyone who may read logs may save them, and saving is in the
[audit log](audit-log.md).

### Settings → Logs

Whether a stack's logs open together or one container at a time, lines at first,
times (local, UTC or none) and wrapping. Kept in the browser; the switches on the
log viewer change the same.

## Address of a stack

The stack lists and a stack's page link to its apps. Say where each answers in
the recipe, with a `brine.address` label on its service (adding it recreates that
container at the next deploy):

```pkl
labels {
  ["brine.address"] = "https://photos.example.com"
}
```

An `http` or `https` address, or a bare host name (opened with `https`). Anything
else, or one carrying a user name or password, is ignored. A stack with several
addresses lists them in a menu (`o` on its page), and search finds it by its
services' names and addresses.

With no address, a stack that publishes exactly one TCP port shows it as `:8201`,
on its page and in the table, and search finds it. It is a link to
`http://<the name or IP you opened Brine at>:8201` only when all of this holds:

- the stack runs on Brine's own host,
- the port is published on every address, or on the one you opened Brine at (a
  port on loopback alone needs Brine opened at `localhost` or that loopback
  address),
- your browser reached Brine directly: through a proxy (a request with a
  `Forwarded` or `X-Forwarded-*` header) the name is the proxy's, not the app's.

A proxy that adds neither header is not noticed, and nothing checks that a web
page answers on the port. A port on loopback alone that is no link says **only on
this machine**, or **only on** the host. A phone's table and the list show the
link, not the text.

## Images, networks and volumes

**Resources** has a tab for each. **Images** lists, pulls and removes (see [Disk usage](#disk-usage)); **Remove** is on an image that
no container uses. The **Unused** chip shows those; an image whose use is not
known is not one of them. An owner then has **Remove unused** beside it, which
opens [Disk usage](#disk-usage) for that host, and with paired hosts asks which
first. The list shows a digest cut to 12 characters, and a
[kept image](going-back.md#kept-images) as **old image, kept** (**kept image** when
only saved data keeps it); the opened line has the whole name, and the filter finds it. For a private registry, open **Private registry** in the pull dialog and give the registry host exactly as
written in the image, a user name and a password or token. Docker Hub and
implicit names are not accepted. The credential is used once, not saved. Use
trusted HTTPS.

**Networks** lists, makes and removes [shared networks](#shared-networks).
**Volumes** are only shown. What a container uses, running or stopped, is in use.
**Probably unused** is only a hint, and **use unknown** means that nothing is
known to use it and not everything could be read; there is no prune.

## Shared networks

A recipe can join a network that exists outside it, by naming it
[external](../dill/docs/recipe.md). **New network** makes one: pick the host and a
name. Under **More** are an IPv4 subnet, a gateway, **Internal** (no way out of
the host) and **IPv6**. It is a bridge network, labelled as made by Brine, and
containers on it find each other by name.

A subnet that overlaps another network, or a route of the host, is refused and
says which. Without one:

- with a range under **Settings → General**, the first free /24 of it is taken,
  and the network is refused when none is free;
- with none set there, the engine picks. Only when it has no range left is the
  first free /26 of the host's `--network-range` taken,
  [as a deploy does](../dill/docs/networks.md#when-the-engine-has-no-address-range-left).

To read the host's routes, an agent that runs in a container starts a
short-lived container on the host's network, from its own image.

Whoever may deploy can make a network. An owner can remove one, when no
container, running or stopped, is attached to it and no stack on that host names
it. One that Brine did not make needs its name typed. The engine's own networks,
Brine's own and a stack's are never offered. The host checks again as it
removes, and refuses while a deploy runs or when it cannot tell.

A stack names a network here when its last deploy, or a plan since, showed it as
external.

When a **Plan** misses an external network, **Create network** opens the same
form for that host and then plans again. Nothing makes one by itself: the recipe
is not changed, and automatic deploys never do it.

## Disk usage

**Resources → Images → Disk usage** shows what takes up a host's disk: images, unused
images, stopped containers, volumes and build cache. It asks the engine only when
you open the view or press **Refresh**, which can take a while. What the engine
does not report reads **not reported** (Podman's build cache, for one).

An owner can remove unused images there. They are listed with their sizes, all
chosen except those no stack here ran; untick any and press
**Remove**. Images share layers, so a removal frees **up to** the sizes shown.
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
- deploy records name a stack Brine does not have and did not delete, as after
  deleting a stack that could not be read with a request still unfinished. Once
  nothing of it is unfinished on its host, delete the folder the page names,
  `<data-dir>/host-deploys/<folder>`;
- a container has an image mounted by name: mount it by image ID instead.

A list serves one removal, for 15 minutes. What is kept is read again before
each image, and the host checks it by ID and without force: **removed**,
**still in use**, **kept** or **unknown**. The rest is left when a stack, plan or
deploy changed, or a deploy started, which waits only for the image being
removed. A pull or deploy since the list was read keeps them all. An image with
several names may need force, and then stays. The view shows the last removal
with its names.

A read-only agent reports disk usage and removes nothing.

## Other hosts

With paired hosts, **Containers**, **Images**, **Networks** and **Volumes** group by
host, this one first; pick one in the header. A group says what is wrong:
**Not connected** or **Refused** (no count, never 0), **Engine unavailable**, **No answer**
(no reply in 5 seconds, with Retry) and **Not refreshed since HH:MM** (dimmed rows).
A list a host could not give is *not readable*, not empty; **Use not fully known**
marks partial container attachments. Dimmed rows offer no change.

This machine's group keeps its last rows the same way, as **Not refreshed since**,
while Brine's own agent has told it the engine's ID. Without that agent, a list
that cannot be read is *not readable*.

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
- Each host's page links to counts (**not read** is not zero).

Brine also reads every connected host's containers about once a minute. That
feeds **Needs attention** (hosts that are refused, not connected or without an engine,
and stopped, unhealthy or restarting containers) and
[events](webhooks.md#outgoing-events). A read is used for 10 minutes; a host
without a current one is named, never counted as fine.

## Console

A shell in a running container (`bash`, or `sh`), as the container's user. **Off
by default**, set per machine:

- Brine's own host: **Console** under Settings on its page in **Hosts**, or
  `--console`;
- a host: tick **Allow consoles** in **Add host**, or in **Change** on its page, and run the new command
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

The shell takes `Tab` and `Esc`; `Shift+Tab` leaves it, for **Close console**.

## Appearance and Live updates

Both are under **Settings** and stored in your browser. **Appearance**: theme,
accent, table density. **Live updates**: polling of the visible inventory, on by
default every 5 seconds (5, 10, 30, 60 or manual).

Brine can be added to a phone's home screen and then opens full screen; Android
offers that over HTTPS only. It needs Brine reachable and sends no notifications.
