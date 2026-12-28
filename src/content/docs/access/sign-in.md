---
title: Password and second factor
description: Sign in as the owner, add a passkey or one-time codes, and get back in when you lose them.
---

Brine has one local owner, who signs in with a user name and a password. Protect
that sign-in with a second factor, and know how to get back in.

![The sign-in page](shot:sign-in)

The user name is `admin`. On its first start Brine prints a password in its log,
once. Change both under **Settings → General → Sign-in**. A new password needs at
least 15 characters. If a flag or a variable such as `BRINE_AUTH_PASSWORD` sets
the value, change it there.

If you change sign-in in Settings, Brine signs out every session and stops the
[metrics key](/automation/metrics/). A restart of Brine signs you out too.

## Add a second factor

Open **Settings → General → Second factor** and press **Add factor**.

| Factor | Works |
|---|---|
| **One-time codes** | Everywhere, plain HTTP too. From an authenticator app |
| **Passkey** | Over HTTPS or at `localhost`, not at an IP address |

![Setting up a second factor](shot:second-factor)

Your first factor gives you ten recovery codes. Each signs you in once. Brine
shows them only now, so save them. **New codes** replaces them.

Turn on **Require a second factor** so that a sign-in without one opens only the
page that adds it. The second factor guards your password sign-in only:
[API tokens](/access/tokens/) work without it.

A passkey works at one name only. That is the name in `--public-url` if you set
it, and otherwise the address you used when you added the passkey. Set up
[HTTPS](/access/security/#open-brine-to-your-network) first, then add it there. At
any other address use a one-time or recovery code.

## When sign-in fails

| What happens | Why |
|---|---|
| A code is refused | The clocks of server and phone differ by more than 30 seconds, or the code was used |
| You start again after the password | You had five minutes and five tries for the second step |
| No one-time codes are accepted | Ten wrong ones in an hour. Passkeys and recovery codes still work |
| Too many attempts | 20 tries in 5 minutes from one address |

Behind a reverse proxy, everyone shares one address and can lock each other out.
[Name the proxy](/access/security/#open-brine-to-your-network) to Brine.

## Lost the password

Stop Brine, reset the password as the user that runs Brine, then start it again.
In a container:

```sh
docker stop brine
docker run --rm --entrypoint brine -v /var/lib/brine:/var/lib/brine \
  ghcr.io/umayr/brine:v%VERSION% --reset-owner-password --data-dir /var/lib/brine
docker start brine
```

Use your own data folder if it is elsewhere, and `podman` on Podman. With
systemd:

```sh
sudo systemctl stop brine
sudo -u brine /usr/local/bin/brine --reset-owner-password --data-dir /var/lib/brine
sudo systemctl start brine
```

Brine prints a new password once. It keeps the user name, the API token and your
second factors, and it stops the metrics key.

## Lost the second factor

Use a recovery code. If you have none, reset the same way, with
`--reset-second-factor` instead of `--reset-owner-password`. This removes every
factor and recovery code. The password and **Require a second factor** stay. If
you run Brine with `--audit-dir`, add it to this command too.

## Next

Let others in with [your own provider](/access/provider/).
