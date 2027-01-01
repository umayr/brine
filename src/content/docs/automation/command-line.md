---
title: Use the command line
description: Install brinectl, log in, and clone, check and deploy your stacks from a terminal.
---

Clone, check and deploy your stacks from a terminal with `brinectl`.

## Install brinectl

Download it for Linux or macOS. Go on only if it says `OK`.

```sh
version=v%VERSION%
os=linux          # darwin on a Mac
arch=amd64        # or arm64
release=https://github.com/umayr/brine/releases/download/$version
curl -fsSL --remote-name-all $release/brinectl-$os-$arch $release/SHA256SUMS
sha256sum --check --ignore-missing SHA256SUMS
```

```sh
sudo install -m 0755 brinectl-$os-$arch /usr/local/bin/brinectl
```

Or copy it out of Brine's container, on the server:

```sh
sudo docker cp brine:/usr/local/bin/brinectl /usr/local/bin/brinectl
```

## Log in

1. [Make a token](/access/tokens/) with the role **Owner**.
2. Run this with your address:

   ```sh
   brinectl login https://brine.example.com
   ```

3. Paste the token and press Enter. It is not shown.

You see `The token acts as: owner.` With Caddy's own certificate, [trust it](/access/https/#4-trust-the-certificate) on this computer first.

:::caution
The token is saved in `~/.config/brine/cli.json`, readable only by your user. An owner's token can change every stack.
:::

## Deploy from a folder

You need `git`, and **Git access** turned on in **Settings → Git**. Git also needs your name before it can commit:

```sh
git config --global user.name "Sam Example"
git config --global user.email sam@example.com
```

1. Clone every stack, then open one. Its folder is its host and name.

   ```sh
   brinectl clone ~/stacks
   cd ~/stacks/nas/media
   ```

2. Change the files, then see what a deploy would change:

   ```sh
   brinectl diff
   ```

3. Commit, push and deploy:

   ```sh
   brinectl deploy -m "Give Jellyfin more memory"
   ```

4. Read the plan and type `y`.

`-m` commits every change in the folder. If you answer no, the files stay saved. Run `brinectl clone` in `~/stacks` for newer ones.

## See what needs attention

```sh
brinectl attention
```

It lists what **Needs attention** shows, and ends with exit code 6 if something does.

## Use the other commands

| Command | Does |
|---|---|
| `stacks`, `status STACK`, `history STACK` | List stacks, containers and requests |
| `logs STACK [SERVICE]` | Print logs |
| `plan STACK`, `apply STACK PLAN-ID` | Plan, then apply that plan |
| `update STACK`, `updates` | Deploy newer images, or list them |
| `goback STACK` | Deploy the earlier version again |
| `restart STACK`, `stop`, `start` | Restart, stop or start |
| `jobs`, `job run`, `job log` | List, run and read a stack's [jobs](/stacks/jobs/) |
| `backup STACK`, `snapshots STACK` | Back up now, or list saved data |
| `routines` | List the [routines](/automation/routines/) |
| `run NAME` | Plan a routine, ask, and follow it to its end. Add `--yes` without a terminal |
| `answer NAME again\|skip\|stop` | Answer a routine that waits for you |
| `open STACK` | Open the stack's page |

`STACK` is `host/name`, such as `nas/media`. In a stack's folder, leave it out. See every [flag and exit code](/reference/flags/#brinectl).

<details>
<summary>A push or clone is refused, or a folder is left alone</summary>

| You see | Do |
|---|---|
| `Brine has a newer version of the files` | `git pull --rebase`, then deploy again |
| `the recipe has errors` | Fix the line shown, then run `deploy -m` again |
| `Author identity unknown` | Set your name and email in Git, as above |
| `left alone` from `clone` | Push or discard your own changes in that folder |

</details>

<details>
<summary>Use it in a script, cron or GitHub Actions</summary>

Give it a [limited token](/access/tokens/#limited-tokens) in a file that only you can read:

```sh
export BRINE_URL=https://brine.example.com
export BRINE_TOKEN_FILE="$HOME/.brine-token"
```

Add `--yes` where it would ask, and `--json` for output to read. To update a stack every night at four, with cron and Brine's image:

```text
0 4 * * * docker run --rm --entrypoint brinectl -v /etc/brine-token:/token:ro -e BRINE_TOKEN_FILE=/token -e BRINE_URL=https://brine.example.com ghcr.io/umayr/brine:v%VERSION% update nas/photos
```

To run a routine from a script, use `brinectl run NAME --yes`.

In GitHub Actions, where the runner must reach Brine:

```yaml
- name: Deploy
  env:
    BRINE_URL: https://brine.example.com
    BRINE_TOKEN: ${{ secrets.BRINE_TOKEN }}
  run: docker run --rm --entrypoint brinectl -e BRINE_URL -e BRINE_TOKEN ghcr.io/umayr/brine:v%VERSION% update nas/photos
```

</details>

<details>
<summary>Your scripts use <code>brine plan</code> or <code>brine apply</code></summary>

These commands moved to `brinectl`, and `brine` now runs only the server and the agent. Change `brine` to `brinectl` in your scripts. A saved run is now a routine: use `brinectl routines`.

</details>

<details>
<summary>Log out</summary>

`brinectl logout` removes the saved file. The token still works until you revoke it in **Settings → API tokens**.

</details>
