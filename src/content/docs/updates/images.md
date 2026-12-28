---
title: Update images
description: Update a stack by hand, or let a rule do it at night.
---

Get newer images, by hand or by a rule.

## Update now

1. Press **Update** on a stack.
2. Press **Pull images**.
3. Read the plan and apply it.

To move to a later version, such as 11.4 → 11.5, open the container's line, read the **Release notes** and press **Change version**. Brine writes the new tag into your file and shows the plan.

![The update line of a stack and its rule](shot:image-update)

Brine looks for newer images by itself. The Dashboard then says **image update waiting**.

## Let a rule do it

1. Press the stack's name, then **Change** beside **Updates**.
2. Choose what the rule may take.
3. Choose the days, the hours and the time zone, then save.

| Choice | Example | Changes your file |
|---|---|---|
| **Same tag** | A newer `11.4` | No |
| **Patch** | 11.4.1 → 11.4.2 | Yes |
| **Minor** | 11.4 → 11.5 | Yes |

A major version always waits for you.

:::caution
A rule updates without asking. Give each service a [health check](/recipes/services/#check-its-health), or a broken update may stay. [Save the data first](/backups/data/).
:::

## Wait a few days

Some releases are withdrawn the next day. In **Settings → Updates**, set **A new version waits** to 3 days.

To take a waiting version at once, press **Update now**.

## If nothing is updated

**History** and one [alert](/automation/alerts/) say why a rule did nothing.

| Reason | Do |
|---|---|
| Changes not deployed, or the last deploy failed | Deploy by hand once |
| The stack comes from Git or needs a second person | Update it by hand |
| **Cannot tell** | Give the image a tag, or the registry a [login](/updates/registries/) |
| **newer image, held by the recipe** | Replace the digest in your file |
| The image is not one plain text, or two services share it | Write `image = "name:tag"` in the service |
| The update cannot be rolled back | Update by hand, or turn rollback off for automatic deploys |

<details>
<summary>What Brine compares, and when</summary>

It looks for a newer image under the same tag about every six hours, and for a later version once a day. It pulls nothing. To look now, open **Change** beside **Updates** and press **Check now**.

It compares only tags of the same shape: `16-alpine` with `17-alpine`, not with `17.2`. `latest` and dates have no later version.

</details>

<details>
<summary>What a rule never does</summary>

It leaves a stopped stack alone, updates one stack at a time on each host, and does not try a failed version again. It needs **Settings → Webhooks** and **Check for newer images** on, as they are at first. Where your file has a `remove` command, each update also deletes expired [saved data](/backups/data/).

</details>
