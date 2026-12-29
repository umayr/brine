---
title: Set up HTTPS
description: Put Caddy in front of Brine so that you can open it from other machines, add hosts and use passkeys.
---

Open Brine from other machines at an address of its own, over HTTPS.

This puts [Caddy](https://caddyserver.com/) in front of the usual Docker install. It needs ports 80 and 443 free on the server.

## 1. Choose a name

In your router's DNS, or your own DNS server, point a name such as `brine.example.com` at the server's address.

## 2. Start Caddy

1. Run `sudo install -d /etc/caddy`. Then write `/etc/caddy/Caddyfile`, with your name:

   ```text title="/etc/caddy/Caddyfile"
   brine.example.com {
       tls internal
       reverse_proxy 127.0.0.1:8080
   }
   ```

2. Start it:

   ```sh
   docker run -d --name caddy --restart unless-stopped --network host \
     -v /etc/caddy/Caddyfile:/etc/caddy/Caddyfile:ro -v caddy_data:/data \
     docker.io/library/caddy:2.10
   ```

## 3. Tell Brine

Remove Brine's container and run it again, with three more flags at the end. Its data stays in `/var/lib/brine`.

```sh
docker stop brine && docker rm brine
docker run -d --name brine --restart unless-stopped --stop-timeout 200 \
  -p 127.0.0.1:8080:8080 \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v /var/lib/brine:/var/lib/brine \
  -v /var/lib/dill/secrets:/var/lib/dill/secrets \
  ghcr.io/umayr/brine:v%VERSION% --bind 0.0.0.0 --data-dir /var/lib/brine \
  --secure-cookies --public-url https://brine.example.com \
  --trusted-proxy 172.17.0.1
```

`172.17.0.1` is where Docker's own network starts. If this prints another address, use that:

```sh
docker network inspect bridge -f '{{(index .IPAM.Config 0).Gateway}}'
```

## 4. Trust the certificate

Caddy signs the certificate itself, so browsers warn until you trust it. Copy it out, then install `caddy-root.crt` as a trusted authority on each computer and phone:

```sh
docker cp caddy:/data/caddy/pki/authorities/local/root.crt caddy-root.crt
```

Open `https://brine.example.com` and sign in. Hosts that you [add](/hosts/add/) need no certificate.

<details>
<summary>Use a certificate that every device trusts already</summary>

You need a domain of your own. Take out the line `tls internal`. Caddy then gets a certificate from Let's Encrypt, if the internet reaches ports 80 and 443 of the server.

To keep those ports closed, use Caddy's [DNS challenge](https://caddyserver.com/docs/automatic-https#dns-challenge). It needs a Caddy with your DNS provider's module.

</details>

<details>
<summary>You use another proxy, or Compose</summary>

The proxy must do what [Secure Brine](/access/security/#open-brine-to-your-network) lists. With Compose, Brine has a network of its own: name its gateway in `--trusted-proxy`.

</details>
