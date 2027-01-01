---
title: Settings file
description: Keep Brine's settings in one Pkl file that Brine reads when it starts.
---

Keep Brine's settings in a file, to copy or version.

1. In **Settings → General**, press **Export** to get your present settings.
2. Start Brine with the file:

   ```sh
   brine --settings /config/brine.pkl
   ```

`BRINE_SETTINGS` works too. In a container, mount the file. Brine reads it once at start. A mistake stops the start and names the line.

```pkl title="brine.pkl"
amends "brine:settings"

updates {
  check = true
  waitDays = 3
}
backup {
  folder = "/srv/brine-backups"
  every = 1.d
  keep = 7
}
groups {
  ["home"] {
    "local/notes"
    "nas/photos"
  }
}
foundations {
  "nas/dns"
  "nas/auth"
}
routines {
  ["Nightly backups"] {
    schedule { at = "03:00"; day = "sun"; zone = "Europe/Berlin" }
    steps {
      new { backup { "local/photos"; "local/notes" }; onFailure = "continue" }
      new { job { "nas/offsite/copy" }; onFailure = "ask" }
    }
  }
}
metrics = true
alerts {
  ["phone"] {
    kind = "ntfy"
    address = "https://ntfy.example.com/homelab"
    tokenFile = "/run/secrets/ntfy"
  }
}
```

## What the file does

- A setting in the file shows **Set by file** and cannot be changed in the page or the API.
- Take it out and restart, and the value saved in Brine is back.
- A group, routine, alert or backup destination replaces a saved one of the same name. A group keeps its note and update rule, and an alert keeps which stacks it is about. A routine named here cannot be changed or deleted in Brine.
- A group or foundation lists `host/name`. `local` is Brine's own host.
- A flag on the command line wins over the file.

## Secrets

The file never holds a secret. It names a file that does: an absolute path, one line, mode 0600 or 0400, owned by Brine's user.

| Alert `kind` | Fields |
|---|---|
| `ntfy`, `webhook` | `address`, `tokenFile` (optional), `private` |
| `pushover` | `userKeyFile`, `tokenFile` |
| `discord`, `slack` | `webhookUrlFile` |
| `email` | `server`, `port`, `encryption`, `user`, `passwordFile`, `from`, `to`, `private` |

- Without the secret line, an alert keeps the secret saved under its name. If there is none, Brine does not start.
- `private = true` allows plain HTTP to your own network.
- `tellMeWhen` lists what to tell.
- `encryption` is `starttls`, `tls` or `none`.

## Blocks

| Block | Fields |
|---|---|
| `updates` | `check`, `waitDays` (0 to 30), `upgradeAgents` |
| `reliability` | `startWhenStorageIsBack`, `alertAfter`, `restartUnhealthy`, `unhealthyFor`, `tries` (1 to 10) |
| `limits` | `memoryPercent` (0 or 5 to 95), `processes`, `logSizeMiB`, `logFiles`, `freeDiskGiB` |
| `jobSchedules` | `timeZone`, such as `"Europe/Berlin"` |
| `git` | `pollInterval` (1 min or more), `submodules`, `submoduleHosts` |
| `networks` | `range` |
| `groups` | Name, then stacks in start order |
| `foundations` | Stacks that start first and update last, as `host/name`, in order |
| `routines` | Name, then `schedule` (`at`, optional `day` and `zone`) and `steps` (one of `deploy`, `update`, `restart`, `stop`, `start`, `backup`, `job`; `onFailure` is `stop`, `continue` or `ask`) |
| `alerts` | Name, then the fields above |
| `destinations` | `kind` (`restic`, `rclone`), `address`, `keep` (default 7), `readBackEvery` (default 30 days), `secret`, `variables` |
| `backup` (of Brine) | `enabled`, `folder`, `every` (`0.s` is by hand), `keep` |
| `agents` | `enabled`, `tools` |
| `tokens` | `endAfter` |
| `warnings` | `noBackup`, `changedOutside`, `diskFull`, `triggerExpired`, `notNow` |
| `metricsHistory` | `enabled`, `keep` |
| `signIn` | `publicUrl`, `issuer`, `clientId`, `clientSecretFile`, `ownerGroup`, `deployerGroup`, `viewerGroup`, `groupsClaim` |
| `metrics`, `webhooks`, `console`, `gitAccess` | `true` or `false` |

A destination's `secret` and `variables` name a secret provider: `connection`, `path`, `key` and an optional `version`. A `secret` without a `connection` is typed on each stack.

| Setting | Unless you set it |
|---|---|
| `webhooks` | On: events and signed requests |
| `warnings` | All on |
| Charts, backups of Brine | On; backups daily, 7 kept |
| `metrics`, `console`, `gitAccess` | Off |

With `folder` and `keep` but no `every`, Brine backs up only by hand.

## What it cannot set

People, passwords, tokens, keys, paired hosts, stacks, variables, repositories, Git and registry logins, catalogs, secret providers, stack webhooks and triggers, requiring a second factor, the Files page, what a stack made from a running app starts with, and which stacks an alert is about.
