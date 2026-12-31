---
title: Edit files with Git
description: Clone a stack's files from Brine, change them with your own tools and push them back.
---

Clone a stack's files, edit them with your own tools and push them back.

## Turn it on

1. Open **Settings → Git** and turn on **Git access**. It is off at first. Press **Save**.

   ![Settings, Git with Git access on](shot:git-access)

2. Open **Settings → API tokens** and create a token. To push, it needs the role **Owner**.

## Clone, change and push

Every stack is a repository of its own, at its host and name:

```sh
git clone https://brine.example.com/git/nas/media.git
cd media
```

Git asks for a username, which can be anything, and a password, which is the token.

[`brinectl`](/automation/command-line/#deploy-from-a-folder) clones every stack at once, gives Git the token and deploys.

Change the files, then commit and push:

```sh
git commit -am "Give Jellyfin more memory"
git push
```

A push saves the files, as **Save** does in the browser. It never deploys. The version is in the stack's **History** tab as **Pushed**.

To see the plan at once, push with an option:

```sh
git push -o plan
```

Then open the stack in Brine and apply.

## When a push is refused

Git says why, and nothing changes. The usual reasons:

- Brine has newer files. Run `git pull --rebase`, then push again.
- The recipe has errors. Git shows the file and line.
- A file's name looks like a secret, such as `.env`. Use [secrets](/stacks/secrets/) instead.

Only the branch `main` is kept, and forced pushes are refused.

:::caution
An owner's token can change every stack. Keep it in your system's keychain, not in the clone address.
:::

<details>
<summary>Tokens that only clone</summary>

A deployer's token can clone, and so can a limited one that may plan or deploy the stack. See [API tokens](/access/tokens/).

</details>

<details>
<summary>Stacks that come from your own Git repository</summary>

Clone and push that repository instead. See [Deploy from Git](/stacks/git/).

</details>
