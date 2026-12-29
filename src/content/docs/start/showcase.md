---
title: What a recipe can do
description: Five recipes to copy, for safe updates, backups, networks, locked-down apps and one file for several servers.
---

Copy what you need from five recipes, each about one thing.

## Update without fear

This is a feed reader and its database. Before a new version replaces the old one, Brine saves the database. If the new version turns out unhealthy, the old container comes back.

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "reader"
secrets { "db-password" }

local postgres = "docker.io/library/postgres:17"
// Miniflux runs as user 65534, so that user owns the password's file.
local login = new Mapping<String, SecretGrant> {
  ["db-password"] {
    target = "/run/secrets/db-password"
    uid = 65534
    gid = 65534
    variable = "PGPASSWORD"
  }
}

services {
  ["db"] {
    image = postgres
    secrets = login
    environment { ["POSTGRES_PASSWORD_FILE"] = "/run/secrets/db-password" }
    mounts { ["/var/lib/postgresql/data"] { volume = "db" } }
    healthcheck { test { "pg_isready"; "-h"; "127.0.0.1"; "-U"; "postgres" } }
  }
  ["app"] {
    image = "docker.io/miniflux/miniflux:2.3.7"
    secrets = login
    environment {
      ["DATABASE_URL"] = "host=db user=postgres sslmode=disable"
      ["RUN_MIGRATIONS"] = "1"
    }
    ports { ["web"] { target = 8080; published = 8080 } }
    dependsOn { ["db"] { condition = "healthy" } }
    healthcheck { test { "/usr/bin/miniflux"; "-healthcheck"; "auto" } }
    snapshot {
      image = postgres
      saveWhile = "running"
      secrets = login
      mounts { ["/backups"] { volume = "backups" } }
      save {
        "sh"
        "-c"
        "pg_dump -h db -U postgres -Fc -f /backups/$DILL_SNAPSHOT_ID.dump"
      }
      keep { count = 5 }
    }
  }
}
volumes { ["db"] {}; ["backups"] {} }
```

Going back does not undo what the new version wrote. That is what the saved copy is for: [Save data before updates](/backups/data/).

## Back up to another machine

`dill.restic` brings the jobs. You say where the data is and where it goes. With `expect`, a deploy is refused while the NAS is not mounted, so the app never runs on an empty folder.

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"
import "dill:helpers" as dill

name = "photos"

local offsite = (dill.restic) {
  name = "photos"
  address = "rest:http://192.168.1.10:8000/photos"
  mounts { ["/data"] { volume = "data" } }
}

secrets = offsite.secrets
jobs {
  ["backup-tools"] = offsite.toolsJob
  ["init"] = offsite.initJob
  ["backup"] = offsite.backupJob
}
services {
  ["app"] {
    image = "docker.io/library/nginx:1.29"
    healthcheck { test = "curl -fs -o /dev/null http://127.0.0.1/ || exit 1" }
    mounts {
      ["/data"] { volume = "data" }
      ["/originals"] {
        bind = "/mnt/nas/photos"
        readOnly = true
        expect { id = "nas-photos" }
      }
    }
    hooks { beforeUp { ["backup-tools"] {} } }
    snapshot = offsite.snapshot
  }
}
volumes { ["data"] {}; ["backup-tools"] {} }
```

A stack with a job in `beforeUp`, like this one, cannot be [rolled back](/stacks/going-back/). Set it up with [Send backups to another machine](/backups/offsite/) and [Wait for late storage](/stacks/keep-running/#wait-for-late-storage).

## Choose each app's network

The downloader reaches the internet only through the VPN. The DNS server gets its own address at home. The cache has no way out at all.

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "network"
networks {
  ["private"] { internal = true }
  ["lan"] {
    driver = "macvlan"
    parent = "eth0"
    ipv4 {
      subnet = "192.168.1.0/24"
      gateway = "192.168.1.1"
      ipRange = "192.168.1.224/27"
    }
  }
}
services {
  ["vpn"] {
    image = "ghcr.io/example/vpn:3"
    capAdd { "NET_ADMIN" }
    devices { new { hostPath = "/dev/net/tun" } }
    ports { ["downloader"] { target = 8080; published = 8080 } }
  }
  ["downloader"] {
    image = "ghcr.io/example/downloader:5"
    network { service = "vpn" }
  }
  ["dns"] {
    image = "ghcr.io/example/dns:1.4"
    networks { ["lan"] { ipv4Address = "192.168.1.53" } }
  }
  ["cache"] {
    image = "docker.io/library/redis:8"
    networks { ["private"] {} }
  }
}
```

If the VPN is replaced, Brine replaces the downloader too. Read more about [networks](/recipes/networks/).

## Lock an app down

This app cannot write outside `/tmp`, gain rights or use up the server. Its password is not in the recipe.

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"

name = "cache"
secrets { "password" }
services {
  ["redis"] {
    image = "docker.io/library/redis:8"
    user = "999:999"
    secrets { ["password"] { uid = 999; gid = 999 } }
    // The password goes into a file in memory, not onto a command line.
    command {
      "sh"
      "-c"
      #"printf 'requirepass "%s"\n' "$(cat /run/secrets/password)" > /tmp/redis.conf"# +
        " && exec redis-server /tmp/redis.conf --save ''"
    }
    ports { ["redis"] { target = 6379; published = 6379; hostIp = "127.0.0.1" } }
    healthcheck { test = "redis-cli ping | grep -q -e PONG -e NOAUTH" }
    readOnlyRootFilesystem = true
    mounts { ["/tmp"] { tmpfs = true; size = 64.mib } }
    capDrop { "ALL" }
    noNewPrivileges = true
    memLimit = 256.mib
    cpus = 0.5
    pidsLimit = 100
  }
}
```

You type the [secret](/stacks/secrets/) in Brine. It goes to the host as a file, not into the recipe or its history.

## Use one file on every server

[Variables](/stacks/variables/) turn parts on and off. One value fills the health check, the settings and the link in Brine.

```pkl title="compose.pkl"
amends "dill:schema@%VERSION%"
import "dill:helpers" as dill

name = "media"

local domain = dill.variable("DOMAIN", "media.example.com")
local settings = new Dynamic {
  title = "Media at \(domain)"
  libraries { "films"; "music" }
}

services {
  ["web"] {
    image = "docker.io/library/nginx:1.29"
    ports { ["web"] { target = 80; published = dill.variable("PORT", 8080) } }
    healthcheck { test = "curl -fs -H 'Host: \(domain)' http://127.0.0.1/ || exit 1" }
    labels { ["brine.address"] = "https://\(domain)" }
    environment { ["SETTINGS"] = new JsonRenderer {}.renderDocument(settings) }
    when (dill.variable("GPU", false)) {
      devices { new { hostPath = "/dev/dri" } }
    }
  }
}
```

Set `GPU` to `true` on the server that has a graphics card. Pkl writes `settings` as JSON, so its commas and quotes are always right.

Every field is in [All fields](/recipes/fields/).
