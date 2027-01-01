---
title: Deploy from Git
description: Keep a stack's files in a Git repository, deploy new commits automatically and push changes from Brine.
---

Keep your stack files in Git and deploy what you commit.

No repository of your own? [Clone the stack's files from Brine](/stacks/git-access/) instead.

:::caution
Git runs as Brine's user, with access to its files and network. Add only repositories and logins that you trust.
:::

## Add a stack

1. [Save a login](#save-a-login) if the repository is private.
2. Choose **New stack → Git**.
3. Type the address and a name.
4. Press **Create**, then **Plan** and apply.

Use an `https` or `ssh` address without a password, or a folder on Brine's machine.

## Deploy new commits

On the **Compose** tab, press **Pull latest**, then **Plan** and apply. Your edits stay.

Or let Brine deploy each new commit.

:::caution
Anyone who can push to the branch can then run containers on your host, without a review. Turning this on can deploy the newest commit at once.
:::

1. On **Compose**, open **Git settings**.
2. Tick **Auto-deploy new commits** and press **Save settings**.

Brine looks every 5 minutes. A [push webhook](/automation/webhooks/) makes it look at once.

## Add many stacks at once

1. Choose **New stack → Git → Add every stack in a repository**.
2. Type the address. Brine lists the folders with a `compose.pkl` or `main.pkl` stack file.
3. Tick folders, name them, choose their hosts and press **Add ticked**.

Nothing is deployed yet.

![A Git repository's page with its stacks](shot:git-repository)

## Push changes from Brine

For a stack with its own address, edit it and press **Push**. For many stacks from one repository:

1. There, tick **Allow changes from Brine**. The login needs write access.
2. Edit, add or delete a stack's files: `.pkl`, and others such as `prometheus.yml`.
3. Press **Review**, write a message and press **Push**.

![The review of a push from the editor to Git](shot:git-push)

## Save a login

Open **Settings → Git** and save one of these:

| For | Save |
|---|---|
| HTTPS | A user name and a token |
| SSH | A key without a passphrase, and the host key. Check its fingerprint |

Get the host key:

```sh
ssh-keyscan git.example.com
```

[Backups of Brine](/backups/brine/) contain the logins.

<details>
<summary>If a new commit is not deployed</summary>

| **Last auto-deploy** | What happens next |
|---|---|
| **Succeeded** | Nothing until a new commit |
| **Failed** | It is not sent again. Commit a fix, or deploy by hand |
| **Refused** | Nothing was sent. Brine tries again |
| **Unknown** | Check the host and [unblock the stack](/stacks/deploy/#unknown-outcome) |
| **Stopped for maintenance** | Nothing until you [bring the stack back](/hosts/maintenance/) |
| **Waiting for a person** | Another version was deployed since. Turn auto-deploy off and on, or deploy by hand |

Set how often Brine looks with **Poll interval**. An uncommitted change stops the pull. A change that needs a person, such as a take-over, is never deployed this way. After [**Go back**](/stacks/going-back/), the stack stays there until a new commit.

</details>

<details>
<summary>If a pull or push fails, or files are missing</summary>

- A pull is refused if a new commit changes a file that you edited.
- **Read-only**, ticked when you add the stack, turns off editing and pushing.
- A push is refused if it holds a file that looks secret, such as `.env` or `*.key`.
- Brine never forces or merges. If someone else changed the same file, choose **Keep mine** or discard your change.
- Plans use the repository's files until you push.
- If the branch was rewritten, pulls stop. **Use the remote's version** lists what you would lose, replaces it and turns auto-deploy off.
- Tick **Fetch submodules** to fetch them. They come from the same host, or one in **Submodule hosts** in **Settings → Git**.
- Git LFS files are not fetched, and a folder that holds them is not deployed.
- If **Create** times out, check whether the stack exists before you try again.

</details>

<details>
<summary>Change a repository with many stacks</summary>

- A folder that disappears is marked **gone**. Its app keeps running.
- A commit to a [shared file](/recipes/sharing/) changes every stack that imports it.
- To move the repository, change **Address**, press **Review**, then **Change**. A stack whose files differ there waits until you apply its plan.
- These stacks are read-only until you allow changes. Find the repository under **Settings → Repositories**.
- **Switch a workspace stack** moves one of your own stacks to a folder of the repository. This cannot be undone.

</details>
