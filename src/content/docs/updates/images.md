---
title: Image updates
description: See when there is a newer image or a later version, update by hand or by rules, and use private registries.
---

Keep your apps current, by hand or by rules that update at night.

## Update now

Press **Update** on a stack. Brine pulls the images, then shows the plan with the old and new image. Apply it to replace the containers. A cancelled update leaves the pulled images on the host.

A service with `pullPolicy = "never"` is not pulled, and a digest pin does not change.

## See what is newer

About every six hours Brine asks the registry whether the tag that runs has another image, and once a day whether there is a later version. **Settings → Updates** turns **Check for newer images** off. **Check now**, under the stack's name and **Change** beside **Updates**, asks at once. Nothing is pulled.

The Dashboard and the stack say **image update waiting**. A container row shows later versions, such as 11.4 → 11.5, with **Release notes** and, for an owner, **Change version**. It edits the image in your file and opens the plan.

![The update line of a stack and its rule](shot:image-update)

| It says | Meaning |
|---|---|
| **newer image, held by the recipe** | Your recipe pins a digest. Edit it to the one in the container's row |
| **Cannot tell** | No tag, a local build, `never`, or a registry that needs a login or does not answer |
| **Not known** | Not checked yet, or the agent is read-only |

Neither **Cannot tell** nor **Not known** means up to date. Versions compare only tags of the same shape: `16-alpine` with `17-alpine`, never `17.2`. Dates and hashes have no later version.

## Update by itself

Off by default. Press the stack's name, **Change** beside **Updates**, and choose the steps (**same tag**, **patch**, **minor**), the days, the hours and the time zone. A major version is always yours to make. A [group](/stacks/groups/) can give its stacks one rule.

:::caution
Before a minor update below 1.0, know that it may break the app. Each automatic update also deletes expired saved data for good where the recipe has a remove command.
:::

**Settings → Updates** has **A new version waits** (0 to 30 days; 3 is a good start), so a release that is withdrawn the next day is not taken.

![Settings, Updates](shot:updates-settings)

A rule can set its own in **Wait, in days**. The wait counts from when Brine first saw the version. **Update now** takes a waiting one at once.

Brine updates one stack at a time on each host. Each update [saves data](/backups/data/) first where the recipe says how. **Same tag** leaves your files alone; **patch** and **minor** write the new tag into them. An image that failed is not tried again by itself.

A rule stops and tells you once, in **History** and by [alert](/automation/alerts/), when:

- the stack needs a second person or comes from Git
- the files have changes that are not deployed, or the last deploy failed, went back or has an unknown outcome
- the check cannot tell, or the image is not written as one string used by that service alone
- the update would change more than the image, or cannot be rolled back although rollback is on

A stopped stack is left alone.

## Private registries

Under **Settings → Registries**, add the address as images name it (`ghcr.io`, `docker.io`, `registry.example.com:5000`), a user name, a password or token and the hosts that may use it. **Test** tries it from a host. It is never shown again, and [backups of Brine](/backups/brine/) contain it.

- The login goes only over HTTPS, to that registry and its token service.
- On Podman, write `docker.io/library/nginx`, not `nginx`.
- For an address such as `localhost:5000`, choose the hosts.
- Only add registries you trust.
- Without a saved login, one the host already has still works.

If a token service is at a private IP address, log in on the host instead.
