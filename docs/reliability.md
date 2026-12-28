# Apps that come back by themselves

**Settings → Reliability** says what Brine does by itself for an app in
trouble. A stack can differ: on its page, press its name, then **Change** beside
**Reliability**. An owner's browser session changes both. It needs
[webhooks](webhooks.md) on, and works on this machine and on paired hosts, with
Docker and Podman.

| Setting | Default |
|---|---|
| Start apps when storage is back | on; alert after 10 minutes |
| Restart unhealthy apps | off; after 5 minutes, at most 3 tries |

## Storage that is late after a reboot

After a reboot a NAS can be mounted later than the engine starts, and an app
would run on an empty folder. For a folder or volume with a
[storage marker](stack-files.md#storage-markers), the engine refuses to start the
app and the services that depend on it while the marker file is missing. The app
shows **waiting for storage**. Once the storage is there with the right marker,
Brine starts what waited, in the recipe's order. Between stacks it follows
[their groups](groups.md#order-when-a-host-starts).

- **A stack from before this version** is not held back yet. If its recipe
  expects a marker, **Change** beside **Reliability** offers **Hold until
  storage is there**: a plan that recreates its containers. An ordinary deploy
  that recreates them does it too.
- **Alert:** when an app still waits after the time you set, or its storage is back
  but it did not start (it is tried 5 times).
- **Storage that disappears while an app runs** gives an alert, within about 15
  minutes. Nothing is stopped.
- Brine must run when the storage comes back, and on a paired host its agent. If
  not, the app stays down until Brine is back, or until you run `dill start`.
- Not held back: a stack with a `privileged` service or one that shares
  another's network, and volumes on Podman before 5.4.

## Apps that share another's network

A service with `network { service = "vpn" }` uses the network of `vpn`, and the
engine does not keep the two together. After its own restart it can fail to start
such a service because `vpn` did not run yet, and it does not try again. A `vpn`
that restarts alone leaves the others running without a network. The same switch,
**Start apps when storage is back**, covers both: once `vpn` runs, Brine starts
what the engine says was down for that reason, and restarts what started before
`vpn` last did. The app shows **no network** until then. Limits and pauses are
those of a start, and a container that stopped for another reason stays so.

A restart or an update of `vpn` through Brine or `dill` restarts the others after
it, and the question or the plan says so.

## Restarting an unhealthy app

When a service's health check has failed for the time you set, Brine restarts that
service. The second try comes at least 15 minutes after the first, later ones an
hour apart. After the last one you get an alert. An hour of health, or a deploy,
starts the count again. A service without a health check is never restarted, nor
one whose storage is gone.

## Limits for apps without their own

One app without a memory limit can use up a host's memory and take everything on
it down. **Settings → Reliability** sets, for every host, what a container gets
where its recipe says nothing: a memory limit (5 to 95 percent of the host's
memory), a process limit, and the size and number of its log files. All are off
until you set them, because turning one on recreates containers. A recipe's own
value always wins.

Nothing changes until you deploy. **Plan** shows each change, marked *host
default*. A stack's Overview names the services that have no memory limit and
will get none, and a host's page counts its running containers without one and
links to the list of them. [The exact rules](../dill/docs/commands.md#host-defaults).

## A full disk

A deploy that creates a container, and the pull of an image, are refused when the
engine's data disk has less than 2 GiB free. Change the amount beside the limits;
0 checks nothing. Stop, down, restore and going back are never refused for it.
Where the free space cannot be read, such as beside an engine in a virtual
machine, the plan says so and goes on.

## When Brine does nothing

- a request on the stack is open, or its outcome is unknown
- you stopped the stack. A service you stopped on its own is left stopped, and so
  is one that shares its network; Brine goes on with the others, and while one is
  stopped it starts and restarts them without what they depend on
- the stack is being moved to another host
- its state or these settings cannot be read
- an agent wrote its source and nobody has [reviewed it](security.md#agents)
- Brine never deployed it
- the agent on its host is older than this feature: the page says **not supported**

Each start and restart is an ordinary request. It is in the stack's History as
**Brine (reliability)** and in the [audit log](audit-log.md) as `brine`.

## What it costs

Brine uses the samples it already takes for [alerts](alerts.md#an-app-broke). Only
stacks that are held for storage cost more: a look makes and removes one small
container for each storage, 0.2 to 0.4 seconds. An app that runs well is looked at
every 15 minutes, one that is unhealthy or lost its storage every 5 minutes, and one
that waits every 30 seconds (about a minute on a paired host), with longer pauses
when the engine does not answer. A host has one look at a time, and at most 4 starts
and restarts run at once. So 20 such stacks that run well are 80 looks an hour;
stacks without a marker cost nothing, however many containers they have. A shared
network adds no look; Podman asks once about each new container that is not on a
bridge network.
