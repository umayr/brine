# Sign-in through a provider

Other people can sign in to Brine through an OpenID Connect provider. The local
owner's password keeps working, whatever the provider does. Without these flags
there is no sign-in button and Brine asks no provider anything.

| Flag | |
|---|---|
| `--public-url` | The address people open Brine at, such as `https://brine.example.com` |
| `--oidc-issuer` | The provider's issuer, exactly as it states it |
| `--oidc-client-id` | Brine's client ID there |
| `--oidc-client-secret-file` | A file holding the client secret: owned by Brine's user, mode 0600 or 0400, not a symlink |
| `--oidc-owner-group`, `--oidc-deployer-group`, `--oidc-viewer-group` | Groups that give each [role](security.md#who-reaches-what) |
| `--oidc-groups-claim` | The claim that lists groups; `groups` unless set |

The first four go together. Addresses are `https`; `http` only for loopback.
The redirect URI to register at the provider is the public URL plus
`/login/oidc/callback`. Open Brine at that same address: the sign-in cookie does
not follow to another one. If the provider's certificate comes from your own CA,
point `SSL_CERT_FILE` at a bundle that holds it.

## Roles

**With group flags**, the groups decide at every sign-in. Someone in several gets
the highest; someone in none does not get in. A change at the provider applies at
the next sign-in: a session lasts up to `--session-ttl` (12 hours), and a
person's [tokens](security.md#personal-tokens) up to 30 days after their last
sign-in. To act at once, disable them in **Settings → People**.

**Without group flags** (a provider that sends none), a new person waits with no
access until an owner gives a role in People, which shows their e-mail, whether
the provider says it checked it, and their subject: the name alone is whatever
the person chose. At most 50 wait: a new person then replaces the one who has
waited longest among those who never had a role. **Remove everyone who waits**
empties the list, and Attention says when it is nearly full.

Anyone the provider lets in can then sign up, and enough of them push a newcomer
off the list before you see them. Limit who may use Brine at the provider.

A person is matched on the provider's issuer and subject, never on name or
e-mail, and is called `sso:<username>` in Brine and its audit log. Once they have
had a role, no one else is ever given that name, and they get it back. Changing
`--oidc-issuer` leaves the old people and their tokens without access.

When a sign-in fails, the page says only that it did; Brine's log and audit log
say why.

## Signing in again

Making a token, giving the owner role and turning a protection off ask for the
owner password, or proof that the person signed in at the provider within the
last ten minutes. Brine takes that only from the ID token's `auth_time`; a
provider that is still signed in can otherwise answer without the person.
**Sign in again** asks with `max_age=60` and `prompt=login`, for which OpenID
Connect requires `auth_time`. A provider that does not send it, or does not ask
the person again, leaves only the owner password.

Authelia 4.39.28 sends `auth_time`, asks for the password again on **Sign in
again** (after showing its consent page, even with `implicit` consent) and
answers with a new `auth_time`. With `max_age=0` it took the password and then
kept answering *Failed to confirm your identity*, so Brine does not send that.

Brine also reads `email` and `email_verified`, to show them in People.

## Authelia

Tried with Authelia 4.39.28, with its file of users. Under
`identity_providers.oidc` (which also needs `hmac_secret` and an RSA key in
`jwks`):

```yaml
clients:
  - client_id: 'brine'
    client_name: 'Brine'
    client_secret: '$pbkdf2-sha512$...'   # authelia crypto hash generate pbkdf2
    public: false
    authorization_policy: 'two_factor'    # tried with one_factor
    consent_mode: 'implicit'
    require_pkce: true
    pkce_challenge_method: 'S256'
    redirect_uris:
      - 'https://brine.example.com/login/oidc/callback'
    scopes: ['openid', 'profile', 'email', 'groups']
    token_endpoint_auth_method: 'client_secret_basic'
```

```
brine --public-url https://brine.example.com \
  --oidc-issuer https://auth.example.com \
  --oidc-client-id brine --oidc-client-secret-file /run/secrets/brine-oidc \
  --oidc-owner-group brine-owners --oidc-viewer-group brine-viewers
```

Authelia leaves groups out of the ID token; Brine reads them from UserInfo, so no
claims policy is needed.

## Authentik

**Not tried against a running Authentik**; from its documentation.

- Create an OAuth2/OpenID provider: client type *Confidential*, a strict redirect
  URI, and **select a Signing Key**. Without one Authentik signs with the client
  secret (HS256), which Brine refuses.
- The issuer is `https://auth.example.com/application/o/<application slug>/`,
  with the trailing slash.
- The default `profile` scope lists groups in `groups`; use the group names in
  the group flags.

## Keycloak

**Not tried against a running Keycloak**; from its documentation.

- Create an OpenID Connect client with *Client authentication* on and the
  standard flow only, with the redirect URI. Set the PKCE method to `S256`.
- Keycloak sends no groups by itself. In the client's dedicated scope add a
  *Group Membership* mapper: token claim name `groups`, *Full group path* off,
  added to the ID token or UserInfo.
- The issuer is `https://auth.example.com/realms/<realm>`.

With *Full group path* on, names arrive as `/brine-owners` and must be given to
the flags that way.
