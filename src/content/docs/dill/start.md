---
title: Use Dill without Brine
description: Install the dill command and deploy your first stack from the terminal.
---

Deploy a stack from the terminal, with no server or web page.

Dill does Brine's deploys, and runs by itself. You need Docker or Podman, and the right to use its socket.

## Install it

:::caution
Access to the engine's socket is root access to the host. A recipe can read files and environment variables, so run only recipes you trust.
:::

1. From the [releases](https://github.com/umayr/brine/releases), download `dill-linux-amd64` and `SHA256SUMS`.
2. Check the file. Go on only if it says `OK`.

   ```sh
   sha256sum --check --ignore-missing SHA256SUMS
   ```

3. Install it:

   ```sh
   chmod +x dill-linux-amd64
   sudo install dill-linux-amd64 /usr/local/bin/dill
   ```

## Deploy your first stack

1. In an empty folder, run `dill init`. It writes a `compose.pkl` like this:

   ```pkl title="compose.pkl"
   amends "dill:schema@%VERSION%"

   name = "myapp"
   services {
     ["web"] {
       image = "docker.io/library/nginx:alpine"
       ports { ["web"] { target = 80; published = 8080 } }
       healthcheck { test = "wget -q -O /dev/null http://127.0.0.1/ || exit 1" }
     }
   }
   ```

2. Check, preview and deploy:

   ```sh
   dill doctor
   dill validate
   dill plan
   dill up
   dill ps
   ```

3. Open `http://192.168.1.10:8080`, with your server's address.

`plan` changes nothing, and exits with 1 when something would change. To remove the containers, run `dill down`. Volumes and networks stay.

Next, [write your own recipe](/recipes/basics/) or see [all commands](/dill/commands/).

## Fix a problem

| You see | Do |
|---|---|
| `... is not managed by stack ...` | Rename or remove the container with that name, or [take it over](/dill/from-compose/) |
| `both Docker and Podman answer here` | Write `engine = "docker"` or `engine = "podman"` in the recipe |
| `permission denied` on the socket | Run as a user who may use the engine |
| A failed or unknown deploy | Follow [Recover a failed deploy](/dill/failures/) |

<details>
<summary>On ARM or macOS, or with another file</summary>

Download `dill-linux-arm64`, `dill-darwin-amd64` or `dill-darwin-arm64` instead. On macOS, use `shasum -a 256` in place of `sha256sum`.

`dill` reads `compose.pkl` in the current folder. For another file, run `dill -f notes.pkl up`.

</details>

<details>
<summary>After you take a service out of the recipe</summary>

`dill up` keeps its containers until you pass `--prune`.

</details>
