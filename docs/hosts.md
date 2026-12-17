# Connecting other hosts

A host connects to Brine with a Brine agent: the same image, started with
`brine agent`. The agent connects out to Brine, so the host needs no open port.

This is new and incomplete. A host can be paired and shows as connected, but
Brine can't read or deploy anything through it yet. The existing
[HTTPS agent](remote-agent-https.md) is separate and works as before.

## Turn it on

Start Brine with `--agents-enabled`. It needs sign-in, so it can't be combined
with `--no-auth`. Hosts run the published image of the same Brine version. If you
built Brine yourself, set `--agent-image` to an image the hosts can pull.

## Pair a host

In Brine, open Hosts and choose **Add host** to get one command. Run it in a root shell on the host. Putting
`sudo` in front isn't enough for Podman, whose command has two parts.

- The command works once, for 15 minutes, until Brine restarts.
- It contains a secret, so don't share or save it. If you put `sudo` in front,
  other users on that host can see it while the command starts.
- It sets what the host allows: **read-only** or **deploy**. The host keeps that
  setting and enforces it; Brine can't raise it. Deploy access is close to root
  on that host.
- To change the name or access, open the host and choose **Edit**. Its command
  first removes the running `brine-agent` container, then starts the new one; the
  host keeps its key and identity. **Add host** never removes a container, so a
  host that is paired with another Brine is not taken over. If Brine refuses the
  new command, the host keeps its old pairing.

On Podman, the command needs rootful Podman with its API socket running
(`systemctl enable --now podman.socket`). Rootless Podman isn't supported yet.

Keep `/var/lib/brine-agent` on the host: it holds the agent's key. To upgrade
the agent, replace its container with a newer image and the same folders; it
needs no new command.

## Behind a proxy

The agent and Brine check each other's keys inside the connection, so a
self-signed certificate works and a proxy can't read or change the traffic.
The proxy must:

- pass WebSocket upgrades for `/agent/connect`, without a login of its own
- allow idle connections for more than 20 seconds
- limit how often one address can connect. Brine sees every agent as coming from
  the proxy, and allows 64 unfinished connections per address.

## Remove a host

Removing a host in Brine ends its connection and its key stops working. It
doesn't stop the agent or any container on the host, and commands you already
handed out still work until they expire.

## Back up

`<data-dir>/hosts` holds the paired hosts and the key that agents know Brine by.
Brine's own [snapshots](control-plane-recovery.md) include it. If that key is
lost, Brine won't start with `--agents-enabled` until you restore the folder, or
remove it and pair every host again.
