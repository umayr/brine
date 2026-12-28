# Settings as a file

Keep Brine's settings in one Pkl file and start Brine with it:

    brine --settings /config/brine.pkl

or set `BRINE_SETTINGS`. For example:

```pkl
amends "brine:settings"

updates {
  check = true
  waitDays = 3
  upgradeAgents = false
}

backup {
  folder = "/srv/brine-backups"
  every = 1.d
  keep = 7
}

groups {
  ["home"] {
    "local/files" // host/name; local is Brine's own host
    "local/photos"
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

Brine reads the file once, at startup, without the network. A file that cannot be
read or has a mistake stops the start, and the message names the line.

## What it does

- What the file names is marked **Set by file** in Settings and cannot be changed
  there or through the API. Everything else works as before.
- The saved settings are kept. Take a setting out of the file, restart, and the
  saved one is back.
- A group, an alert destination or a destination for stacks in the file takes the
  place of a saved one of the same name. What the file cannot name of it stays: a
  group's note and update rule, and which stacks an alert is about.
- A group's stacks are each `host/name`, or the start stops. One that no host has
  is shown on the group, and no update rule of the group is removed until it is
  found or taken out of the file.
- An option on the command line wins over the file.
- **Settings → General → Export** writes the present settings as such a file. Of
  the switches below it writes those that differ from the default.

## Switches

An option wins over the file, the file over what was saved in Settings, and that
over the default.

| Setting | Default |
| --- | --- |
| `webhooks` (events and signed requests; not alerts, schedules or starting apps again) | on |
| `metricsHistory.enabled` | on |
| `backup.enabled`, `every`, `keep` | on, `24.h`, 7 |
| `metrics` (the Prometheus page) | off |
| `console` (on Brine's own host) | off |

`backup.folder` with `keep` and no `every` backs up by hand only.

## Secrets

The file never holds a secret. It names a file that holds it: an absolute path to
a private file (mode 0600 or 0400) of the user Brine runs as, one line.

| Alert | Fields |
| --- | --- |
| ntfy, webhook | `address`, `tokenFile` (optional), `private` |
| Pushover | `userKeyFile`, `tokenFile` |
| Discord, Slack | `webhookUrlFile` |
| E-mail | `server`, `port`, `encryption`, `user`, `passwordFile`, `from`, `to`, `private` |

An export leaves these out, as comments. An alert destination without such a line
keeps the secret saved in Brine under the same name, and Brine does not start
where there is none.

## What it can set

`updates`, `reliability`, `limits` ([apps without their own](reliability.md#limits-for-apps-without-their-own):
`memoryPercent`, `processes`, `logSizeMiB`, `logFiles`, `freeDiskGiB`), `git` (new repositories and Git stacks), `networks`,
`groups`, `alerts`, `destinations` (backups of stacks), `backup` (Brine's own),
`agents`, `tokens`, `metricsHistory`, `metrics`, `webhooks`, `console` and
`signIn`. Pkl's own `pkl eval` does not know `brine:settings`; `brine` does.
Alerts and reliability need sign-in.

## What it cannot set

- Data: people and their roles, passwords, tokens and keys, paired hosts, stacks,
  variables and repositories.
- Git credentials, registry logins, catalogs and the secret providers (which have
  [their own file](secrets.md)).
- Outgoing and incoming webhooks and schedules.
- Requiring a second factor, the Files page, and what a stack made from a running
  app starts with.
- Which stacks or groups an alert is limited to, and a group's note and update rule.
- The other command-line options.
