---
title: Registries
description: Give Brine a login for a private registry, for deploys and for pulls from the Images page.
---

Pull images that need a login, from a company's registry, a private package or a registry at home.

## A login for deploys

1. Open **Settings → Registries**. You need to be the owner.
2. Type the **Address** as your images name it, such as `ghcr.io`, `docker.io` or `registry.example.com:5000`.
3. Type the **Username** and the **Password or token**. A token that can only read is enough.
4. Choose the **Hosts that may use it**, then press **Save login**.
5. Press **Test** to try it from a host.

:::caution
Save a login only for a registry you trust. Brine asks the registry once, but the engine then asks it again by itself.
:::

Deploys, updates and checks for newer images use the login, for images of exactly that registry. It is never shown again, and [backups of Brine](/backups/brine/) contain it.

- On Podman, write `docker.io/library/nginx` in your stack file, not `nginx`.
- A Docker Hub login is not used on a host where Docker has registry mirrors.

Without a saved login, **Update** lets you type one before you press **Pull images**. It is used once. This does not work for Docker Hub.

## A login for pulls from the Images page

The Images page does not use saved logins. Type one for each pull:

1. Open **Resources → Images** and press **Pull**.
2. Type the **Image reference** with the registry's address, such as `registry.example.com/notes:2.1`.
3. Open **Private registry** and fill in **Registry host**, **Registry username** and **Registry password or token**.
4. Press **Pull**.

The login is not saved. This form does not take Docker Hub.

## A registry on your own network

| Case | What to do |
|---|---|
| Plain HTTP | A saved login is never sent over it. Give the registry HTTPS |
| Your own certificate | Make every host that pulls trust it |
| `localhost:5000` or `registry:5000` | It is another registry on each host, so choose the hosts |
| Its sign-in (token) service has a private IP address | Save no login. Pull on the host yourself, as below |

For the last case, run these on the host, then **Plan** and apply in Brine:

```sh
docker login registry.example.com:5000
docker pull registry.example.com:5000/notes:2.1
```

The deploy then uses the image that is on the host. **Update** cannot pull it, so for a newer image run `docker pull` again, then **Plan**.
