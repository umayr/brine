---
title: Stop a host for maintenance
description: Stop every stack on a host in order, and later start exactly those again.
---

Stop every stack on a host before you restart or repair it. Later, bring back exactly those.

## Stop all

1. Open **Hosts**, then the host.
2. Press **Stop all**.
3. Read what it stops and what it leaves running.
4. Press **Stop all** again.

Brine stops one stack after the other. [Foundations](/stacks/keep-running/#start-first-update-last) stop last. It leaves the stack that Brine itself runs in, and containers that Brine did not deploy.

![What Stop all would stop](shot:stop-all)

If an app says [not now](/stacks/hooks/), its stack keeps running and the page says so.

## Bring back

Press **Bring back**. Foundations start first. Stacks that were stopped before **Stop all** stay stopped.

![A host stopped for maintenance](shot:stopped-for-maintenance)

## Meanwhile

Nothing automatic starts or stops these stacks: no update rule, schedule, webhook, routine or Git deploy. You still can. If you start or stop one yourself, **Bring back** leaves it as it is.

Press **Dismiss** to forget the list. The stacks stay stopped.

<details>
<summary>Who can use it</summary>

Owners, and deployers who may use every stack. Someone with chosen stacks cannot.

</details>
