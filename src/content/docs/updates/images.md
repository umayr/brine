---
title: Image updates
description: See when there is a newer image or a later version, update a stack yourself or let a rule do it.
---

Keep your apps current, by hand or with a rule that updates them at night.

## Update now

1. Press **Update** on a stack. Brine lists the images it will pull.
2. Press **Pull images**.
3. Read the plan, which shows the old and new images, and apply it.

Pulled images stay on the host even if you do not apply. A service with `pullPolicy = "never"` is not pulled. An image pinned to a digest does not change. For images that need a login, see [Registries](/updates/registries/).

## See what is newer

Brine checks about every six hours for a newer image under the same tag, and once a day for a later version. Checking pulls nothing.

- The Dashboard and the stack say **image update waiting**.
- A container's line shows a later version, such as 11.4 → 11.5, with **Release notes**.
- **Change version** (owner) writes the new tag into your stack file and shows the plan.

![The update line of a stack and its rule](shot:image-update)

To check at once, press the stack's name, **Change** beside **Updates**, then **Check now**. To stop the checks, turn off **Check for newer images** in **Settings → Updates**.

| It says | What it means |
|---|---|
| **newer image, held by the recipe** | Your file pins a digest. Change it to the one in the container's line |
| **Cannot tell** | The image has no tag, is built locally or is never pulled, or the registry needs a login or does not answer |
| **Not known** | Not checked yet, or the host's agent is read-only |

Neither of the last two means up to date. Versions are compared only between tags of the same shape: `16-alpine` with `17-alpine`, not with `17.2`. Tags such as `latest` or a date have no later version.

## Update by itself

1. Press the stack's name, then **Change** beside **Updates**.
2. Choose what the rule may take. A major version is always yours to make.
3. Choose the days, the hours and the time zone, then save.

| Step | Takes |
|---|---|
| **Same tag** | A newer image under the tag you have. Your files stay as they are |
| **Patch** | Such as 11.4.1 to 11.4.2. The new tag is written into your file |
| **Minor** | Such as 11.4 to 11.5. The new tag is written into your file |

:::caution
A minor version below 1.0 may break the app. Each automatic update also deletes expired [saved data](/backups/data/) for good where your stack file has a `remove` command.
:::

A rule needs webhooks and the checks to be on, as they are at first. It updates one stack at a time on each host, and [saves data](/backups/data/) first where your file says how. A [group](/stacks/groups/) can give its stacks one rule.

### Wait before a new version

A release is sometimes withdrawn the next day. In **Settings → Updates**, set **A new version waits** to a number of days, up to 30. It is 0 at first, and 3 is a good start. A rule can have its own **Wait, in days**.

![Settings, Updates](shot:updates-settings)

The wait counts from when Brine first saw the version. **Update now** takes a waiting one at once.

### When a rule stops

The rule does nothing, and says why in **History** and in one [alert](/automation/alerts/), when:

- the stack needs a second person or comes from Git
- you have changes that are not deployed
- the last deploy failed, was taken back or has an unknown result
- the check cannot tell whether an image is newer
- your file does not write the image as one piece of text that only this service uses
- the update would change more than the image
- rollback is on and this update cannot be rolled back

A stopped stack is left alone. A version that failed is not tried again by itself.
