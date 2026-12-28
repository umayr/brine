---
title: Install
description: Run Brine with Docker, Compose, Unraid, Podman or systemd, and sign in for the first time.
---

Get Brine running on your server and sign in.

You need Linux on amd64 or arm64, with Docker 26 or newer or Podman 4.9 or newer. Choose [Docker](#docker), [Compose](#compose), [Unraid](#unraid), [Podman](#podman) or [systemd](#systemd).

:::danger
Brine uses the engine's socket, and whoever controls that socket has root on the server. Do not open Brine to the internet without reading [Security](/access/security/).
:::

## Docker

```sh
sudo install -d -m 0700 /var/lib/brine
docker run -d --name brine --restart unless-stopped --stop-timeout 200 \
  -p 127.0.0.1:8080:8080 \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v /var/lib/brine:/var/lib/brine \
  -v /var/lib/dill/secrets:/var/lib/dill/secrets \
  ghcr.io/umayr/brine:v%VERSION% --bind 0.0.0.0 --data-dir /var/lib/brine
docker logs brine
```

Keep the two folders at the same path inside and outside the container. With a named volume or two different paths, some stacks cannot be deployed. The long stop timeout lets a running deploy finish.

## Compose

```yaml title="compose.yaml"
services:
  brine:
    image: ghcr.io/umayr/brine:v%VERSION%
    container_name: brine
    restart: unless-stopped
    stop_grace_period: 200s
    ports:
      - "127.0.0.1:8080:8080"
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
      - /var/lib/brine:/var/lib/brine
      - /var/lib/dill/secrets:/var/lib/dill/secrets
    command: ["--bind", "0.0.0.0", "--data-dir", "/var/lib/brine"]
```

```sh
sudo install -d -m 0700 /var/lib/brine
docker compose up -d
docker logs brine
```

## Unraid

Unraid keeps `/var/lib` in memory, so a reboot empties it. Use folders on your pool:

```sh
docker run -d --name brine --restart unless-stopped --stop-timeout 200 \
  -p 127.0.0.1:8080:8080 \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v /mnt/cache/appdata/brine:/mnt/cache/appdata/brine \
  -v /mnt/cache/appdata/brine-secrets:/mnt/cache/appdata/brine-secrets \
  ghcr.io/umayr/brine:v%VERSION% --bind 0.0.0.0 \
  --data-dir /mnt/cache/appdata/brine \
  --secrets-dir /mnt/cache/appdata/brine-secrets
docker logs brine
```

The Appdata Backup plugin stops containers while it runs, Brine too.

## Podman

These commands run Brine without root. Rootless Podman cannot use [secret files](/stacks/secrets/).

```sh
systemctl --user enable --now podman.socket podman-restart.service
sudo loginctl enable-linger "$USER"
sudo install -d -m 0700 -o "$(id -u)" /var/lib/brine
podman run -d --name brine --restart always --stop-timeout 200 \
  -p 127.0.0.1:8080:8080 \
  -v "/run/user/$(id -u)/podman/podman.sock:/run/podman/podman.sock" \
  -v /var/lib/brine:/var/lib/brine \
  ghcr.io/umayr/brine:v%VERSION% --bind 0.0.0.0 --data-dir /var/lib/brine \
  --engine podman --engine-socket unix:///run/podman/podman.sock
podman logs brine
```

Containers start at boot only with `--restart always` and `podman-restart`. For rootful Podman, enable both units without `--user`, drop `-o`, use `sudo podman`, mount `/run/podman/podman.sock`, and also create and mount `/var/lib/dill/secrets`.

## systemd

Without a container, you need Docker, `git`, `ca-certificates` and a system with glibc (not Alpine).

```sh
version=v%VERSION%
arch=amd64        # or arm64
release=https://github.com/umayr/brine/releases/download/$version
source=https://raw.githubusercontent.com/umayr/brine/$version/packaging
curl -fsSL --remote-name-all $release/brine-linux-$arch $release/SHA256SUMS \
  $source/brine.service $source/brine.env.example
sha256sum --check --ignore-missing SHA256SUMS
```

Continue only if it says `OK`:

```sh
sudo install -m 0755 brine-linux-$arch /usr/local/bin/brine
sudo useradd --system --home /var/lib/brine --shell /usr/sbin/nologin brine
sudo usermod -aG docker brine
sudo install -m 0644 brine.service /etc/systemd/system/
sudo install -d -m 0750 /etc/brine
sudo install -m 0600 brine.env.example /etc/brine/brine.env
sudo systemctl daemon-reload
sudo systemctl enable --now brine
sudo journalctl -u brine
```

To choose your own password, set `BRINE_AUTH_PASSWORD` in `/etc/brine/brine.env` and restart.

The releases also have binaries for macOS. Download one with `curl`, run `chmod +x` on it, then start it.

Installed with systemd, Brine cannot write secret files. Use a container if your stacks need them. For Podman, change `User`, `Group`, `ExecStart` and the socket in the unit.

## Sign in for the first time

The log shows the username `admin`, a password and an API token. It shows them once, so save them now.

The commands above let only the server itself reach Brine. From another computer, open a tunnel and leave it running:

```sh
ssh -L 8080:localhost:8080 you@192.168.1.10
```

Open `http://localhost:8080` and sign in. You see **What do you want to run?**

![The sign-in page](shot:sign-in)

To use Brine without a tunnel, put a proxy with TLS in front of it and add `--secure-cookies`. Change the password in **Settings → General**. If you lose it, see [Sign in](/access/sign-in/).

Next, [run your first stack](/start/first-stack/). Before you update Brine later, read [Upgrade](/reference/upgrade/).
