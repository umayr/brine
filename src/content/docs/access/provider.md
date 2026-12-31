---
title: Sign in with a provider
description: Let other people sign in through Authelia, Authentik, Keycloak or another OpenID Connect provider.
---

Let others sign in with your OpenID Connect provider, such as Authelia.

:::caution
With an `https` `--public-url`, nobody can sign in over plain HTTP any more. A passkey from another address stops working, so keep your recovery codes at hand.
:::

## Set it up

**Settings → People → Let others in** shows these steps with your own address.

1. At the provider, add a client with the redirect URI `https://brine.example.com/login/oidc/callback`.
2. Put the client secret in a file owned by Brine's user, mode `0600` or `0400`, not a symlink.
3. Start Brine with these flags. The first four go together:

   ```sh
   brine --public-url https://brine.example.com \
     --oidc-issuer https://auth.example.com \
     --oidc-client-id brine --oidc-client-secret-file /run/secrets/brine-oidc \
     --oidc-owner-group brine-owners --oidc-viewer-group brine-viewers
   ```

4. Open Brine at that address and press **Sign in with SSO**.

In a container, add the flags after the image name, and mount the secret file. Write the issuer exactly as the provider states it.

The group flags give each [role](/access/people/); `--oidc-deployer-group` adds deployers. Without group flags, a new person waits until [you give them access](/access/people/#give-access).

The owner password still works, under **Use the owner password**, even when the provider is down.

## If it fails

The page only says that sign-in failed. Brine's log and the [audit log](/access/audit/) say why.

If you change `--oidc-issuer`, the people you had, and their tokens, lose access.

<details>
<summary>Your provider is Authelia</summary>

These settings are tried with Authelia 4.39.28. Put them under `identity_providers.oidc`, which also needs `hmac_secret` and an RSA key in `jwks`. You need no claims policy.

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

</details>

<details>
<summary>Your provider is Authentik or Keycloak</summary>

These steps follow each product's documentation and are not tried against a running server.

| | Authentik | Keycloak |
|---|---|---|
| Client | OAuth2/OpenID provider, *Confidential*, strict redirect URI | OpenID Connect, *Client authentication* on, standard flow only, PKCE `S256` |
| Signing | **Select a Signing Key**, or Brine refuses the sign-in | Default |
| Groups | In the default `profile` scope | Add a *Group Membership* mapper: claim `groups`, *Full group path* off, in ID token or UserInfo |
| Issuer | `https://auth.example.com/application/o/<slug>/` with the slash | `https://auth.example.com/realms/<realm>` |

</details>

<details>
<summary>You use your own certificate, another groups claim or plain HTTP</summary>

For a certificate from your own CA, set the variable `SSL_CERT_FILE` to a bundle that holds it. `--oidc-groups-claim` names the claim that lists groups; it is `groups` unless set. Addresses are `https`; `http` works only for loopback.

</details>

<details>
<summary>Brine asks you to sign in again</summary>

People from the provider meet this when they make a token, give the owner role or turn a protection off. Enter the owner password, or press **Sign in again**: a sign-in at the provider within the last ten minutes. If the provider cannot prove that time (`auth_time`), only the password works.

</details>
