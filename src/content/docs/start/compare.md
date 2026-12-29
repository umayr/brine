---
title: Compare with other tools
description: Where Portainer, Dockge, Komodo, Arcane, Dockhand, Sencho and plain Docker Compose are better than Brine, and where Brine is.
tableOfContents: false
---

Pick the tool that fits you. It may not be Brine.

## Pick another tool if

| You want | Pick |
|---|---|
| A tool that many people have used for years | Portainer, Dockge or Komodo |
| To keep your Compose files | Any of the others. Brine converts them once |
| A small, simple page for Compose | Dockge |
| To build images | Komodo, Arcane or Portainer |
| Swarm | Portainer, Komodo or Arcane |
| Kubernetes | Portainer |
| Many hosts, and builds and deploys in one place | Komodo |
| Backups of volumes without writing anything | Arcane or Dockhand |
| Deploys stopped when an image has known security holes | Sencho |
| No web page at all | Docker Compose, or [`dill`](/dill/start/) |

:::caution
Brine is experimental. Its first release was in November 2026, few people use it, and it has no licence yet.
:::

## Pick Brine if

- you want to read what a deploy will do to each container before it does it.
- you want the old containers back when a stack's deploy fails.
- you want to run an earlier deploy again, with its files and its images.
- you want data saved before an update changes an app.
- you want mistakes refused while you write. [Why Pkl](/start/why-pkl/)

## Side by side

Free editions only.

| | Brine | Portainer CE | Dockge | Komodo | Arcane | Dockhand | Sencho | Docker Compose |
|---|---|---|---|---|---|---|---|---|
| **You write** | Pkl | Compose | Compose | Compose | Compose | Compose | Compose | Compose |
| **Plan of each container before a deploy** | Yes | No | No | No | No | No | No | As steps, with `--dry-run` |
| **Old containers back if a deploy fails** | Yes, most stacks | No | No | No | No | Not documented | Remakes them after an early crash | No |
| **Earlier deploy, run again** | Yes | No | No | From a Git commit | Restores its files | From a backup | Only the one before | No |
| **Several hosts** | Yes | Yes | Yes | Yes | Yes | Yes | Yes | One at a time |
| **Podman** | Yes | With root | Yes | In Docker's place | Yes | Yes, with limits | Not documented | Through Podman |
| **Git** | Deploys, pushes edits | Deploys | No | Deploys, pushes edits | Deploys, pushes edits | Deploys | Deploys | Reads a repository |
| **Updates by itself** | Same tag, patch or minor | No | No | Same tag | Same tag or a version range | Same tag | Same tag | No |
| **Data saved before an update** | Yes, with a command you write | No | No | No | No | No | No | No |
| **Backups of volumes** | Yes, with a command you write | No | No | No | Yes | Yes, in beta | Yes, through its API | No |
| **Sign-in with your provider** | Yes | Yes | No | Yes | Yes | Yes | Yes | No sign-in |
| **Roles** | Yes | Paid | No | Yes | Yes | Paid | Yes | No |
| **Builds images** | No | Yes | No | Yes | Yes | Only in a stack | Only in a stack | Yes |
| **Swarm, Kubernetes** | No | Both | No | Swarm | Swarm | No | No | No |
| **Needs a database server** | No | No | No | MongoDB or FerretDB | No | No | No | No |
| **First release** | 2026 | 2016 | 2023 | 2023 | 2025 | 2025 | 2026 | 2013 |
| **Licence** | None yet | Zlib | MIT | GPL-3.0 | BSD-3-Clause | BSL 1.1, paid for business use | AGPL-3.0 | Apache-2.0 |

Portainer CE [ends with version 2.45](https://www.portainer.io/blog/portainer-3-is-kubernetes-first-not-kubernetes-only), which gets fixes until August 2027. Dockge's last release was in March 2025.

## How this was checked

On 28 December 2026, from each tool's documentation and, for most, its source. None of the other tools was run for this page.

Versions: Brine %VERSION%, Portainer CE 2.45.6, Dockge 1.5.0, Komodo 2.4.0, Arcane 3.5.1, Dockhand 1.0.62, Sencho 0.99.0, Docker Compose 5.8.1.

Is something wrong or out of date? [Open an issue](https://github.com/umayr/brine/issues).
