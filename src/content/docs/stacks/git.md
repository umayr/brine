---
title: Git
description: Keep a stack's files in a Git repository, deploy new commits automatically and push changes from Brine.
---

Keep your stack files in Git and let Brine deploy new commits.

:::caution
Git runs as Brine's user, with its files and network, and this is not a sandbox. Use only repositories and credentials you trust.
:::

## Add a private repository's login

Under **Settings → Git**, save a user name and token for HTTPS, or an SSH private key without a passphrase. For SSH, also paste the server's host key (from `ssh-keyscan`) and check its fingerprint. A login is used only for its host and never shown again. [Backups of Brine](/backups/brine/) contain it.

## Create a stack from a repository

Choose **New stack → Clone Git** and give the address, a name and, if you need them, branch, folder and entrypoint. Addresses use `https`, `ssh` or a local path, without a password in them. **Read-only** turns off the editor and push. If creating times out, check whether the stack exists before you try again.

On the stack's **Compose** tab, **Pull latest** fetches the newest commit. It keeps your uncommitted edits, and stops if a commit changes the same file.

## Deploy new commits by itself

In **Git settings** on the **Compose** tab, tick **Auto-deploy new commits** and press **Save settings**. Brine checks every 5 minutes (at least 1), and at once on a [push webhook](/automation/webhooks/).

Each commit is deployed once, without review. A failed one is not sent again. An uncommitted change stops the pull. Deploys that need a person, such as a take-over, are never automatic.

**Last auto-deploy** shows **Succeeded**, **Failed**, **Refused** (nothing was sent, so it is tried again) or **Unknown**. A deploy declined for a passing reason, such as a busy stack, is sent up to three times. **Waiting for a person** means that another version was deployed since this commit was sent.

A stack that went back stays there until a new commit. Switching auto-deploy off and on deploys the branch's newest commit.

## Many stacks in one repository

Choose **Add every stack in a repository** on the new-stack form. Brine lists folders that hold `compose.pkl` or `main.pkl`. Tick them, name them, pick hosts and press **Add ticked**. Nothing is deployed and auto-deploy is off.

![A Git repository's page with its stacks](shot:git-repository)

These stacks are read-only and share one fetch. A folder that disappears is marked **gone**, and its app keeps running. Find the page again under **Repositories**. **Switch a workspace stack to a folder** there changes where a stack's files come from, and cannot be undone.

To move the repository, change **Address** and press **Review**. A stack whose files differ there waits until you apply its plan.

A stack can import `.pkl` files from elsewhere in the repository, such as `import "../shared/web.pkl"`. A commit to that file changes every stack that imports it. See [sharing recipe files](/recipes/sharing/).

## Change files from Brine

On the repository's page, tick **Allow changes from Brine**. The saved login then needs write access. Edit the stack's `.pkl` files, press **Review**, write a message and press **Push**.

![The review of a push from the editor to Git](shot:git-push)

Plans keep using the repository's files until you push. A push is never forced or merged. If someone else changed the same file, choose **Keep mine** or discard yours.

A stack with its own address has **Push** too. It refuses names that look secret, such as `.env` or `*.key`.

## When the branch was rewritten

Pulls stop. **Use the remote's version** lists what would be lost, then replaces it, and turns auto-deploy off.

## Submodules

Tick **Fetch submodules** for a repository or stack. They may come from the repository's host or the **Submodule hosts** in **Settings → Git**. Git LFS files are not fetched, and a folder that holds them is not deployed.
