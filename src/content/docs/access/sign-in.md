---
title: Secure your sign-in
description: Change the owner password, add a passkey or one-time codes, and get back in when you lose them.
---

Protect the owner sign-in with a second factor, and get back in.

## Change the password

Brine has one local owner, `admin`. It printed the password in its log, once, on its first start.

Change the user name and password under **Settings → General → Sign-in**. A new password needs at least 15 characters. Every session is signed out, and the [metrics key](/automation/metrics/) stops.

## Add a second factor

1. Open **Settings → General → Second factor** and press **Add factor**.
2. Choose a factor:

   | Factor | Works |
   |---|---|
   | **One-time codes** | Everywhere, plain HTTP too. From an authenticator app |
   | **Passkey** | Over HTTPS or at `localhost`, not at an IP address |

3. Save the ten recovery codes. Brine shows them only now, and each signs you in once.
4. Turn on **Require a second factor**.

![Setting up a second factor](shot:second-factor)

A passkey works at one name only, so [set up HTTPS](/access/security/#open-brine-to-your-network) first. [API tokens](/access/tokens/) work without a second factor.

Behind a proxy, [name it to Brine](/access/security/#open-brine-to-your-network). Otherwise everyone shares one sign-in limit and can lock each other out.

## Lost the password

Run this as the user that runs Brine. In a container:

```sh
docker stop brine
docker run --rm --entrypoint brine -v /var/lib/brine:/var/lib/brine \
  ghcr.io/umayr/brine:v%VERSION% --reset-owner-password --data-dir /var/lib/brine
docker start brine
```

Use your own data folder if it is elsewhere, and `podman` on Podman. Brine prints a new password once. Your second factors and API token stay, and the metrics key stops.

## Lost the second factor

Use a recovery code. With none left, reset as above, with `--reset-second-factor` instead of `--reset-owner-password`. It removes every factor and recovery code.

<details>
<summary>You run Brine with systemd or with an audit folder</summary>

With systemd:

```sh
sudo systemctl stop brine
sudo -u brine /usr/local/bin/brine --reset-owner-password --data-dir /var/lib/brine
sudo systemctl start brine
```

To reset the second factor with `--audit-dir` set, add that flag to the command too.

</details>

<details>
<summary>A sign-in fails</summary>

| What happens | Why |
|---|---|
| A code is refused | The clocks of server and phone differ by more than 30 seconds, or the code was used |
| You start again after the password | You had five minutes and five tries for the second step |
| No one-time codes are accepted | Ten wrong ones in an hour. Passkeys and recovery codes still work |
| Too many attempts | 20 tries in 5 minutes from one address |

</details>

<details>
<summary>A setting or passkey is not as you expect</summary>

If a flag or a variable such as `BRINE_AUTH_PASSWORD` sets the user name or password, change it there. A restart of Brine signs you out.

A passkey's name is the one in `--public-url`, or else the address where you added it. At any other address, use a one-time or recovery code.

**New codes** replaces your recovery codes. A password reset keeps the user name. A second-factor reset keeps the password and **Require a second factor**.

</details>

Let others in with [your own provider](/access/provider/).
