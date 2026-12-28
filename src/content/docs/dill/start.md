---
title: Use Dill without Brine
description: Install the dill command and deploy your first stack from the terminal.
---

Dill is the program that does Brine's deploys, and you can run it by itself. Here you
install it and deploy one stack from the terminal, with no server or web page.

You need Docker or Podman on the machine, and the right to use its socket.

:::caution
Access to the engine's socket is root access to the host. A recipe can read files and
environment variables, so run only recipes you trust.
:::

## Install

1. From the [releases](https://github.com/umayr/brine/releases), download
   `dill-linux-amd64` (or `linux-arm64`, `darwin-amd64`, `darwin-arm64`) and
   `SHA256SUMS`.
2. Check the file, then install it:

   ```sh
   sha256sum --check --ignore-missing SHA256SUMS
   chmod +x dill-linux-amd64
   sudo install dill-linux-amd64 /usr/local/bin/dill
   ```

   On macOS use `shasum -a 256` in place of `sha256sum`. Go on only if it says `OK`.

3. Run `dill doctor`. It checks the engine and Pkl, which is inside `dill`.

## Your first stack

1. In an empty folder, run `dill init`. It writes a `compose.pkl` like this:

   ```pkl title="compose.pkl"
   amends "dill:schema@%VERSION%"

   name = "myapp"
   services {
     ["web"] {
       image = "docker.io/library/nginx:alpine"
       ports { ["web"] { target = 80; published = 8080 } }
     }
   }
   ```

2. Check it, see what would change, and deploy:

   ```sh
   dill validate
   dill plan
   dill up
   dill ps
   ```

`validate` needs no engine. `plan` changes nothing and exits with 1 when something would
change. Then open `http://192.168.1.10:8080`, with your server's address.

To stop and remove the containers, run `dill down`. Volumes and networks stay.

## What can go wrong

| You see | Do |
|---|---|
| A container of that name is not the stack's own | Rename or remove it, or [take it over](/dill/from-compose/) |
| Both Docker and Podman answer | Write `engine = "docker"` or `engine = "podman"` in the recipe |
| `permission denied` on the socket | Run as a user who may use the engine |
| A failed or unknown deploy | [What to do](/dill/failures/) |

`dill` reads `compose.pkl` in the current folder. Another file: `dill -f notes.pkl up`.

`dill up` keeps containers of services you took out of the recipe, until you pass
`--prune`. See [all commands](/dill/commands/) and
[how to write a recipe](/recipes/basics/).
