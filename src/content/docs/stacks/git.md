---
title: Git
description: Keep a stack's files in a Git repository, deploy new commits automatically and push changes from Brine.
---

Keep your stack files in a Git repository and let Brine deploy what you commit.

:::caution
Git runs as Brine's user, with access to its files and network. Add only repositories and logins that you trust.
:::

## Add a stack from a repository

1. For a private repository, [save its login](#private-repositories) first.
2. Choose **New stack → Clone Git**.
3. Give the address and a name. Branch, folder and entrypoint are optional.
4. Press **Create**. Then **Plan** and apply.

The address starts with `https` or `ssh`, or is a folder on Brine's machine. It must hold no password. Tick **Read-only** to turn off editing and pushing. If creating times out, check whether the stack exists before you try again.

## Get new commits

On the stack's **Compose** tab, press **Pull latest**, then **Plan** and apply. Your uncommitted edits stay. If a new commit changes the same file, nothing is pulled.

## Deploy new commits by itself

1. On the **Compose** tab, open **Git settings**.
2. Tick **Auto-deploy new commits** and press **Save settings**.

:::caution
Auto-deploy runs each new commit without a review, and turning it on can deploy the newest one at once. Anyone who can push to the branch can then run containers on your host.
:::

Brine looks every 5 minutes, or as you set **Poll interval**. A [push webhook](/automation/webhooks/) makes it look at once. An uncommitted change stops the pull. A change that needs a person, such as a take-over, is never deployed this way.

| **Last auto-deploy** | What happens next |
|---|---|
| **Succeeded** | Nothing until a new commit |
| **Failed** | It is not sent again. Commit a fix, or deploy by hand |
| **Refused** | Nothing was sent. Brine tries again |
| **Unknown** | Check the host and [unblock the stack](/stacks/deploy/#unknown-outcome) |
| **Waiting for a person** | Another version was deployed since. Turn auto-deploy off and on, or deploy by hand |

After you use [**Go back**](/stacks/going-back/), the stack stays on the earlier deploy until a new commit.

## Add many stacks from one repository

1. Choose **New stack → Clone Git → Add every stack in a repository**.
2. Give the address. Brine lists the folders that hold a `compose.pkl` or `main.pkl` stack file.
3. Tick folders, name them, choose their hosts and press **Add ticked**.

Nothing is deployed, and auto-deploy is off. These stacks are read-only. Find the repository again under **Repositories**.

![A Git repository's page with its stacks](shot:git-repository)

- A folder that disappears is marked **gone**. Its app keeps running.
- Stacks can [share files](/recipes/sharing/). A commit to a shared file changes every stack that imports it.
- To move the repository, change **Address**, press **Review**, then **Change**. A stack whose files differ there waits until you apply its plan.
- **Switch a workspace stack** moves one of your own stacks to a folder of the repository. This cannot be undone.

## Change files from Brine

For a stack with its own address, edit it and press **Push**. A push is refused if it holds a file that looks secret, such as `.env` or `*.key`.

For stacks from a repository's page:

1. On that page, tick **Allow changes from Brine**. The saved login then needs write access.
2. Edit a stack's `.pkl` files.
3. Press **Review**, write a message and press **Push**.

![The review of a push from the editor to Git](shot:git-push)

Plans use the repository's files until you push. Brine never forces or merges. If someone else changed the same file, choose **Keep mine** or discard your change.

## Private repositories

Under **Settings → Git**, save one of these. It is used only for its host and is never shown again. [Backups of Brine](/backups/brine/) contain it.

| For | Save |
|---|---|
| HTTPS | A user name and a token |
| SSH | A private key without a passphrase, and the server's host key. Check the fingerprint |

This prints the host key:

```sh
ssh-keyscan git.example.com
```

## Less common

- If the branch was rewritten, pulls stop. **Use the remote's version** lists what you would lose, replaces it and turns auto-deploy off.
- Tick **Fetch submodules** to fetch them. They may come from the same host, or from a host in **Submodule hosts** in **Settings → Git**.
- Git LFS files are not fetched, and a folder that holds them is not deployed.
