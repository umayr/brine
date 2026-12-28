---
title: Password and second factor
description: Sign in as the owner, add a passkey or one-time codes, and get back in when you lose them.
---

Brine has one local owner, who signs in with a user name and a password. This
page adds a second factor and shows how to recover.

![The sign-in page](shot:sign-in)

The user name is `admin`. On its first start Brine prints a password, once, in its
log. Change both under **Settings → General → Sign-in**. A new password needs at
least 15 characters. Changing sign-in signs out every session and revokes the
[metrics key](/automation/metrics/). A restart of Brine signs you out too.

If a flag or variable such as `BRINE_AUTH_PASSWORD` sets the value, change it
there.

## Add a second factor

Open **Settings → General → Second factor** and press **Add factor**.

| Factor | Works |
|---|---|
| **One-time codes** | Everywhere, plain HTTP too. From an authenticator app |
| **Passkey** | Over HTTPS or at `localhost`, not at an IP address |

![Setting up a second factor](shot:second-factor)

Your first factor gives you ten recovery codes. Each signs you in once, and they
are shown only now, so save them. **New codes** replaces them.

**Require a second factor** makes a sign-in without one open only the page that
adds it.

A passkey works only at one name: that of `--public-url` if set, otherwise the
address you used when you added it. At any other address use a one-time or
recovery code. Behind a proxy, pass the browser's `Host` header on, port included.

## When sign-in fails

| What happens | Why |
|---|---|
| A code is refused | The clocks of server and phone differ by more than 30 seconds, or the code was used |
| You start again after the password | You had five minutes and five tries for the second step |
| No codes are accepted | Ten wrong one-time codes in an hour. Passkeys and recovery codes still work |
| Too many attempts | 20 tries in 5 minutes from one address |

Behind a reverse proxy all users share one address and can lock each other out.
Name the proxy with `--trusted-proxy`.

## Lost the password

Stop Brine and run this as the user that runs it:

```sh
brine --reset-owner-password --data-dir /var/lib/brine
```

It prints a new password once, keeps the user name and API token, and revokes the
metrics key. Second factors stay.

In a container:

```sh
docker stop brine
docker run --rm --entrypoint brine -v /var/lib/brine:/var/lib/brine \
  ghcr.io/umayr/brine:v%VERSION% --reset-owner-password --data-dir /var/lib/brine
docker start brine
```

## Lost the second factor

Use a recovery code. If you have none, stop Brine and run the same way:

```sh
brine --reset-second-factor --data-dir /var/lib/brine
```

This removes every factor and recovery code. Add `--audit-dir` if Brine runs with
it. The password and the requirement stay.

## Next

Let others in with [your own provider](/access/provider/), and put Brine
[behind HTTPS](/access/security/#open-brine-to-your-network).
