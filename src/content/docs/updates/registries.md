---
title: Log in to a registry
description: Give Brine a login for a private registry, for deploys and for pulls from the Images page.
---

Pull private images from a company, a package registry or your home server.

## Save a login

:::caution
Save a login only for a registry you trust. Brine asks the registry once, but the engine then asks it again by itself.
:::

1. Open **Settings → Registries**. You need to be the owner.
2. Type the **Address** as your images name it, such as `ghcr.io`, `docker.io` or `registry.example.com:5000`.
3. Type the **Username** and the **Password or token**. A token that can only read is enough.
4. Choose the **Hosts that may use it** and press **Save login**.
5. Press **Test** to try it from a host.

Deploys, updates and checks for newer images now use it, for that registry only. It is never shown again, and [backups of Brine](/backups/brine/) contain it.

## Pull from the Images page

The Images page does not use saved logins.

1. Open **Resources → Images** and press **Pull**.
2. Type the **Image reference** with the registry, such as `registry.example.com/notes:2.1`.
3. Open **Private registry** and fill in **Registry host**, **Registry username** and **Registry password or token**.
4. Press **Pull**.

The login is not saved. This form does not take Docker Hub.

## Use a registry on your network

| Case | What to do |
|---|---|
| Plain HTTP | Give the registry HTTPS. A saved login is never sent over HTTP |
| Your own certificate | Make every host that pulls trust it |
| `localhost:5000` or `registry:5000` | Choose the hosts: it is another registry on each |
| Its sign-in (token) service has a private IP address | Save no login. Pull on the host, as below |

For the last case, run these on the host. Then **Plan** and apply.

```sh
docker login registry.example.com:5000
docker pull registry.example.com:5000/notes:2.1
```

The deploy uses that image. **Update** cannot pull it, so run `docker pull` again for a newer one.

<details>
<summary>If a pull still fails with a saved login</summary>

- On Podman, write `docker.io/library/nginx` in your stack file, not `nginx`.
- A Docker Hub login is not used on a host where Docker has registry mirrors.

</details>

<details>
<summary>Update once without saving a login</summary>

Without a saved login, **Update** lets you type one before you press **Pull images**. It is used once. This does not work for Docker Hub.

</details>
