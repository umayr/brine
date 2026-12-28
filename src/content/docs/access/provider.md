---
title: Sign in with a provider
description: Let other people sign in through Authelia, Authentik, Keycloak or another OpenID Connect provider.
---

After this page, others sign in to Brine with their account at your OpenID Connect
provider. The owner password keeps working, even when the provider is down.

## Set it up

1. At the provider, add a client for Brine with the redirect URI
   `https://brine.example.com/login/oidc/callback`.
2. Put the client secret in a file owned by Brine's user, mode `0600` or `0400`,
   not a symlink.
3. Start Brine with these flags. The first four go together.

| Flag | Value |
|---|---|
| `--public-url` | The address people open Brine at |
| `--oidc-issuer` | The provider's issuer, exactly as it states it |
| `--oidc-client-id` | Brine's client ID |
| `--oidc-client-secret-file` | Path of the secret file |
| `--oidc-owner-group`, `--oidc-deployer-group`, `--oidc-viewer-group` | Groups that give each [role](/access/people/) |
| `--oidc-groups-claim` | Claim that lists groups; `groups` unless set |

```sh
brine --public-url https://brine.example.com \
  --oidc-issuer https://auth.example.com \
  --oidc-client-id brine --oidc-client-secret-file /run/secrets/brine-oidc \
  --oidc-owner-group brine-owners --oidc-viewer-group brine-viewers
```

In a container, add the flags after the image name. Addresses are `https`; `http`
only for loopback. For a certificate from your own CA, point `SSL_CERT_FILE` at a
bundle that holds it.

The sign-in page now has **Sign in with SSO**, and the password is under **Use the
owner password**. Open Brine at the `--public-url` address.

## Authelia

These settings are tried with Authelia 4.39.28. Put them under
`identity_providers.oidc`, which also needs `hmac_secret` and an RSA key in
`jwks`. Brine reads groups from UserInfo, so you need no claims policy.

```yaml title="configuration.yml"
clients:
  - client_id: 'brine'
    client_name: 'Brine'
    client_secret: '$pbkdf2-sha512$...'   # authelia crypto hash generate pbkdf2
    public: false
    authorization_policy: 'two_factor'
    consent_mode: 'implicit'
    require_pkce: true
    pkce_challenge_method: 'S256'
    redirect_uris:
      - 'https://brine.example.com/login/oidc/callback'
    scopes: ['openid', 'profile', 'email', 'groups']
    token_endpoint_auth_method: 'client_secret_basic'
```

## Authentik and Keycloak

These steps follow each product's documentation and are not tried against a
running server.

| | Authentik | Keycloak |
|---|---|---|
| Client | OAuth2/OpenID provider, *Confidential*, strict redirect URI | OpenID Connect, *Client authentication* on, standard flow only, PKCE `S256` |
| Signing | **Select a Signing Key**, or Brine refuses the sign-in | Default |
| Groups | In the default `profile` scope | Add a *Group Membership* mapper: claim `groups`, *Full group path* off, in ID token or UserInfo |
| Issuer | `https://auth.example.com/application/o/<slug>/` with the slash | `https://auth.example.com/realms/<realm>` |

## Sign in again

Making a token or giving the owner role asks for the owner password, or for
**Sign in again**: proof that you signed in at the provider in the last ten
minutes. A provider that does not send `auth_time` leaves only the password.

## If it fails

The page only says that sign-in failed. Brine's log and the
[audit log](/access/audit/) say why.

Changing `--oidc-issuer` leaves earlier people and their tokens without access.
