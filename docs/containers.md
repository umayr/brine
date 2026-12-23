# Containers, images, networks and settings

This page is about this machine. For paired hosts see
[containers across hosts](hosts.md#containers-across-hosts) and
[images, networks and volumes across hosts](hosts.md#images-networks-and-volumes-across-hosts).

## Containers

**Containers** lists, inspects, starts, stops and restarts containers, and
streams their logs over SSE.

- For a Dill-managed container on a local stack, Start, Stop and Restart run the
  Dill operation for that one service of its owning stack (same lock, history
  and secret refusals as stack actions; Dill decides dependencies), and refuse
  if the stack, its identity or the service labels cannot be confirmed. A Dill
  outcome that cannot be confirmed is shown as unknown, not success.
- **Emergency stop** is the explicit exception: it stops that one managed
  container directly through the engine and is logged.
- Unmanaged containers are controlled directly through the engine.
- Turn off Follow and Reload for a bounded snapshot of the logs; the viewer
  filters and keeps at most 1,000 lines and 1 MiB of log text. A live attachment
  runs for up to five minutes; after a disconnect, reload explicitly to read a
  fresh tail.
- Local Docker details show live CPU, engine-reported memory, cumulative network
  bytes, health and restarts. Sampling respects browser Live Updates preferences
  or can be refreshed manually; no metrics are retained.
- An opt-in [console](local-container-console.md) opens a shell in a running
  container.

## Images

**Images** lists, pulls and removes images. For a one-time authenticated pull,
open **Private registry credentials** in the signed-in local pull dialog. Enter
the exact explicit registry host (including port, if used) from the image
reference, plus a username and password or token. This path does not accept
Docker Hub credentials or implicit registry names. Brine passes the credential
to the configured engine and does not save it or reuse it for Dill. Use a
trusted HTTPS Brine session, engine, and registry; the engine controls TLS,
mirrors, and token challenge destinations.

## Networks and volumes

**Networks & volumes**, under **More**, is a read-only inventory with observed
container attachments and advisory engine-reported unused candidates. It is not
a deletion or prune workflow.

## Appearance and Live Updates

Both are under **Settings** (`/settings`) and are kept in your browser.
**Appearance** sets theme, accent and table density, with live previews and
reset. **Live Updates** sets how often the visible stack inventory is polled: on
by default, every 5 seconds; 5, 10, 30 or 60 seconds, or manual.
