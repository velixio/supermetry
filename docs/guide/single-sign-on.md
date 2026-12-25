# Single sign-on

People can sign in to Supermetry with the account they have at your identity provider, such as Keycloak or Dex. Supermetry uses OpenID Connect (OIDC), and one server has one provider.

Single sign-on is off until you configure it. Passwords keep working next to it unless you [turn them off](#only-single-sign-on).

- [Set it up](#set-it-up)
- [Provider by provider](#provider-by-provider)
- [How people get in](#how-people-get-in)
- [Two-factor authentication](#two-factor-authentication)
- [Only single sign-on](#only-single-sign-on)
- [When you cannot get in](#when-you-cannot-get-in)
- [Troubleshooting](#troubleshooting)
- [What is stored](#what-is-stored)

## Before you start

- `SUPERMETRY_BASE_URL` must be the address people open in the browser. Use `https`.
- The provider must be reachable under the same address from the browser **and** from the Supermetry server. In Docker, an address such as `http://localhost:8080` means the Supermetry container itself, so use the provider's real host name.
- The clocks of the server and the provider should agree within a minute. With Keycloak's default settings, a server clock that is 5 minutes ahead already stops every sign-in.
- Test with a second browser or a private window, and stay signed in as an administrator in the first one.

## Set it up

1. At the provider, create a client (some call it an application). It must be a **confidential** client, one with a secret, and use the **authorization code** flow. Enter this redirect address, with your own host name:

   ```text
   https://analytics.example.com/api/private/auth/oidc/callback
   ```

   It must match exactly. After the start, Supermetry also writes it to its log as `redirect_url`.

2. Allow the scopes `openid`, `email` and `profile`.

3. Add these settings to the file with your other `SUPERMETRY_*` settings (`.env` for Docker, `/etc/supermetry/supermetry.env` for a binary install):

   ```sh
   SUPERMETRY_OIDC_ISSUER=https://id.example.com/realms/example
   SUPERMETRY_OIDC_CLIENT_ID=supermetry
   SUPERMETRY_OIDC_CLIENT_SECRET=CHANGE_ME
   SUPERMETRY_OIDC_NAME=Example ID
   ```

   The issuer is the provider's own name for itself. Open `<issuer>/.well-known/openid-configuration` in a browser and copy the value of `"issuer"`, including a slash at the end if there is one.

4. If the provider is in a private network or uses plain `http`, also set `SUPERMETRY_ALLOW_PRIVATE_OIDC=true`. Plain `http` is accepted only in a private network. Use `https` wherever you can.

5. Restart Supermetry. With Docker Compose, run `docker compose up -d supermetry`; `docker compose restart` does not read a changed `.env`.

6. Connect your own account first: sign in with your password, open **Account → Security** and choose **Connect to Example ID**. Then sign out, and sign in with the **Continue with Example ID** button.

[Configuration](configuration.md#single-sign-on) lists every setting. Supermetry starts even if the provider is down, and asks it only when someone signs in.

## Provider by provider

We ran the complete sign-in with **Keycloak 26.8.4** and **Dex 2.46.1**. The other sections follow the provider's own documentation. **We have not tested them**, and menus change; if something differs, the provider's documentation is right.

| Provider | Issuer | Tested |
|---|---|---|
| Keycloak | `https://id.example.com/realms/<realm>` | yes |
| Dex | the `issuer` value of its configuration | yes |
| Authelia | `https://auth.example.com` | no |
| Authentik | `https://auth.example.com/application/o/<slug>/` | no |
| Pocket ID | `https://id.example.com` | no |
| Google | `https://accounts.google.com` | no |
| Microsoft Entra ID | `https://login.microsoftonline.com/<tenant ID>/v2.0` | no |

### Keycloak

In your realm, create a client of the type OpenID Connect:

- **Client authentication:** on. It is off by default, and is on the second page of the wizard. It gives the client a secret, which is on the **Credentials** tab after you save.
- **Standard flow:** on. The other flows are not needed.
- **Valid redirect URIs:** the redirect address from above. It is on the third page.

Each person needs an email address in Keycloak to accept an invitation.

### Dex

Add a client to the existing configuration of Dex and restart it. This is only the part for Supermetry; Dex also needs its storage, its web address and its users or a connector, as described in [its documentation](https://dexidp.io/docs/getting-started/):

```yaml
issuer: https://dex.example.com
staticClients:
  - id: supermetry
    name: Supermetry
    secret: CHANGE_ME
    redirectURIs:
      - https://analytics.example.com/api/private/auth/oidc/callback
```

We tested with the password database built into Dex. With a connector, the email address and the fresh sign-in depend on the system behind it.

### Authelia (not tested)

Add a client under `identity_providers.oidc.clients`, as described in [its documentation](https://www.authelia.com/configuration/identity-providers/openid-connect/clients/):

```yaml
- client_id: supermetry
  client_name: Supermetry
  client_secret: '$pbkdf2-sha512$...'
  authorization_policy: two_factor
  redirect_uris:
    - https://analytics.example.com/api/private/auth/oidc/callback
  scopes: [openid, email, profile]
```

- Authelia stores a hash of the secret. `SUPERMETRY_OIDC_CLIENT_SECRET` takes the secret itself.
- With `authorization_policy: two_factor`, which is the default, Authelia asks for a second factor. You can then consider [`SUPERMETRY_OIDC_MFA=provider`](#two-factor-authentication).

### Authentik (not tested)

Create an application with an **OAuth2/OIDC** provider ([documentation](https://docs.goauthentik.io/add-secure-apps/providers/oauth2/)):

- Enter the redirect address from above.
- Choose a **Signing Key**. Without one, Authentik signs with the client secret, which Supermetry does not accept.
- Keep the issuer mode in which each provider has its own issuer. The issuer ends with a slash.

### Pocket ID (not tested)

Open **Administration → Clients → Add client** ([documentation](https://pocket-id.org/docs/setup/connect-an-app)):

- Keep the client type **Confidential** and enter the redirect address as the callback URL.
- Copy the secret at once. Pocket ID shows it only once.
- Nobody can use a new client at first. On its **Access** tab, choose the groups that may.
- Pocket ID shows a discovery URL. The issuer is that address without `/.well-known/openid-configuration`.

### Google (not tested)

Create an OAuth client of the type **Web application** in the Google Cloud console ([documentation](https://support.google.com/cloud/answer/15549257)):

- Enter the redirect address from above. Google requires `https` and a public domain name; an IP address is not accepted.
- Google shows the full secret only when you create the client.
- Google [does not list](https://developers.google.com/identity/openid-connect/openid-connect) the request for a new sign-in (`prompt=login`) that Supermetry sends when someone connects an account. We do not know whether Google ignores or refuses it, so try connecting before you rely on it.
- Google does not normally say when a person signed in. See [Confirming important actions](#confirming-important-actions).
- Anyone with a Google account can reach the sign-in, unless you limit the client to your organization at Google. In Supermetry they still need an invitation or a connected account.

### Microsoft Entra ID (not tested)

Register an application in the Microsoft Entra admin center ([documentation](https://learn.microsoft.com/en-us/entra/identity-platform/v2-protocols-oidc)):

- Add the platform **Web** with the redirect address from above, and create a client secret.
- Use the issuer with your own **tenant ID**. Addresses with `common` or `organizations` do not work, because they serve many organizations.
- People need an email address in Entra ID to accept an invitation.
- Add the optional claim `auth_time` to the ID token, so that people can [confirm important actions](#confirming-important-actions).

## How people get in

Supermetry recognizes a person by the issuer and the ID that the provider gave them, never by the email address. If someone's address changes at the provider, nothing changes here.

### New people: invite them

Invite people as usual. On the invitation page they continue with the provider, and Supermetry creates their account without a password.

- The address at the provider must be the invited one.
- Nobody gets an account just by signing in. Without an invitation or a connected account, the sign-in is refused.

### People who already have an account: connect it

Each person connects their own account once:

1. Sign in with the password and open **Account → Security**.
2. Choose **Connect to Example ID**. Supermetry asks for the password, and for a code if two-factor authentication is on.
3. Sign in at the provider. It asks even if you are signed in there, so that the right account is connected.

Afterwards the page shows once which address the connected account has at the provider. If it is the wrong one, disconnect it right away. The password keeps working, and an email tells the owner about the connection. A new password does not end the connection; Supermetry reminds people of that when they change or reset it.

One account can be connected to one person at the provider, and the other way around.

### Disconnect

- **Your own account:** in **Account → Security**. You need a password first. If your account has none, set one under **Account → Profile**.
- **Someone else's account:** an instance administrator can do it on the user's page, for example when the provider gave a person a new account. If the user has no password, send them a password reset link first and disconnect the account when they have set one. Administrators can only be disconnected by themselves.
- **While passwords are turned off:** nobody can be disconnected, see [Only single sign-on](#only-single-sign-on).

Disconnecting signs the person out everywhere they had signed in through the provider. The browser in which you disconnect your own account stays signed in.

### How long a session lasts

A session opened through the provider ends after 24 hours, however active it is. Change that with `SUPERMETRY_OIDC_SESSION_HOURS`. Sessions opened with a password last up to 90 days.

If you block someone at the provider, they stay signed in to Supermetry until their session ends. To end it now, disable the user in Supermetry or sign them out everywhere.

### Confirming important actions

Deleting an organization, setting up two-factor authentication and similar actions ask people to confirm who they are. People with a password use it. People without one sign in at the provider again: **Confirm at Example ID** opens a new tab, and afterwards they choose **Continue** in the first one. What they typed there stays.

That works only if the provider says when the person signed in (`auth_time`). Keycloak and Dex do. If yours does not, a person without a password sets one with a reset link, which Supermetry offers at that point. Only accounts that already have two-factor authentication in Supermetry can confirm without that.

## Two-factor authentication

`SUPERMETRY_OIDC_MFA` decides who asks for the second factor:

| Value | What happens |
|---|---|
| `local` (default) | Supermetry asks everyone who turned on two-factor authentication here for a code, also after a sign-in through the provider. |
| `provider` | Supermetry trusts the provider and asks for no code of its own at that sign-in. This also satisfies a two-factor requirement set by an administrator. |

Choose `provider` only if the provider requires a second factor from **everyone** who can use this client. Supermetry cannot check that. With either value, signing in with a password and confirming an important action still need the code from everyone who turned on two-factor authentication here.

## Only single sign-on

With `SUPERMETRY_PASSWORD_SIGNIN=false` people sign in only through the provider.

Before you turn passwords off:

1. Connect the account of at least one administrator and sign in with it.
2. Ask everyone to connect their account. After the start, the log says how many are not connected. They cannot sign in any more.

What changes:

| | With passwords turned off |
|---|---|
| Sign in or sign up with a password | Not possible |
| Invitations | Accepted through the provider only |
| Accounts created by an administrator, the admin API or `supermetry user create` | Refused. Send an invitation instead |
| Disconnecting | Refused, because the person could not get back in |
| Passwords that people have | Still confirm important actions. They can be changed and reset, but do not sign anyone in |
| Sessions that connected people opened with a password | End at the start |

**A new server or a change of provider does not lock out the administrators.** As long as no active administrator is connected to the configured provider, administrators can still sign in with their password: on the sign-in page they choose **Sign in as an administrator**. This does not help when the provider fails: an administrator is still connected then, so passwords stay off. Follow [When you cannot get in](#when-you-cannot-get-in). Such a session ends as early as one opened through the provider. Supermetry writes a warning to its log and an entry to the instance audit log each time this way in opens (`instance.password_signin.opened`) or closes (`instance.password_signin.closed`).

**Several servers on one database** all need the same setting. Restart every one of them after a change. A server that still runs with the old setting keeps accepting passwords, and the sessions it opens work on the others too.

**Someone is not connected yet?** This happens to everyone after a change of provider, because the connections belong to the old one.

- People who are still signed in and have a password connect as usual, under **Account → Security**.
- Everyone else needs passwords for a while: set `SUPERMETRY_PASSWORD_SIGNIN=true` and restart. People without a password, such as those who accepted an invitation through the provider, set one with **Forgot password?** or with a reset link from an administrator. They sign in with the password and connect their account. Then turn passwords off again.

People without a password should **not sign out** before passwords are turned on: a new password does not sign them in while passwords are off.

**The provider gave a person a new account?** Nobody can be disconnected while passwords are turned off, not even by an administrator. So:

1. Set `SUPERMETRY_PASSWORD_SIGNIN=true` and restart.
2. Disconnect the person's account. If it has no password, send a reset link first.
3. The person signs in with the password and connects the new account.
4. Set `SUPERMETRY_PASSWORD_SIGNIN=false` and restart.

If that person is an administrator, no other administrator can disconnect them; the attempt is refused with status 403. In step 2 they sign in with their own password and disconnect themselves in **Account → Security**. Without a password, they use **Forgot password?** first, or you [print a reset link](#when-you-cannot-get-in).

## When you cannot get in

If the provider is down or its settings are wrong, you need access to the server:

1. Set `SUPERMETRY_PASSWORD_SIGNIN=true` and restart Supermetry. Everyone with a password can sign in again.
2. If you have no password or forgot it, print a reset link. This works without a mail server:

   ```sh
   # Docker Compose
   docker compose exec supermetry /supermetry user reset-password --email you@example.com --print

   # Binary install
   sudo supermetry user reset-password --email you@example.com --print
   ```

   The link works once and expires in 1 hour, or in 24 hours for an account that has never signed in. Whoever has it can set your password, so do not paste it into a chat or a ticket, and remember that it can stay in the history of your terminal or in the logs of a CI job. The instance audit log records that a link was made and that a password was reset, but not the link. Without `--print`, the command sends the link by email when a mail server is configured.

3. When the provider works again, sign in through it once to check. If you had turned passwords off, set `SUPERMETRY_PASSWORD_SIGNIN=false` again and restart Supermetry. Until then, everyone with a password can sign in with it.

People who are signed in stay signed in while the provider is down, until their session ends.

## Troubleshooting

### Supermetry does not start

| Message | What to do |
|---|---|
| `SUPERMETRY_OIDC_ISSUER, _CLIENT_ID and _CLIENT_SECRET must all be set together` | Set all three, or none. |
| `SUPERMETRY_PASSWORD_SIGNIN=false needs a sign-in provider` | Configure the provider first, or remove the setting. |
| `SUPERMETRY_OIDC_ISSUER: ... (SUPERMETRY_ALLOW_PRIVATE_OIDC=true allows ...)` | Check the address. For a provider in a private network, set the named setting. |
| `SUPERMETRY_OIDC_MFA must be local or provider`, `SUPERMETRY_OIDC_SESSION_HOURS must be between 1 and 720` | Correct the value. |

### The sign-in fails

When a sign-in fails, the address in the browser ends with a reason, for example `/login?sso_error=no_account`. The page says why in plain words. If somebody is signed in to Supermetry in the same browser, it also says who, and that account stays signed in.

| `sso_error=` | Meaning | What to do |
|---|---|---|
| `no_account` | No Supermetry account belongs to this person. | Invite them, or let them connect their account. If they have an account with the same address, they connect it: the provider did not say that it verified the address, so Supermetry does not mention the account. |
| `exists` | An account has this email address but is not connected. | Sign in with the password and connect it in **Account → Security**. |
| `email` | The invitation is for another address. | Use the invited account at the provider, or send a new invitation. |
| `invitation` | The invitation was used, expired or withdrawn. | Send a new one. |
| `account` | The account is disabled, or its password must be reset first. | An administrator checks the user. |
| `expired` | The sign-in took more than 10 minutes, was already used, or the browser did not send its cookie. | Start again from the sign-in page. If it happens every time, check that `SUPERMETRY_BASE_URL` is the address in the browser. |
| `denied` | The provider refused, or the person cancelled. | Check at the provider whether this person may use the client. Dex does not send people back after **Cancel**: they stay on its error page and open the Supermetry sign-in page again. |
| `rate_limited` | Too many attempts. | Wait a minute. |
| `setup` | The server has no administrator yet. | Use the setup link from the log first. |
| `person` | Someone else signed in at the provider, or the session here changed meanwhile. | Repeat it with your own account. |
| `not_fresh` | The confirmation is older than 10 minutes, or the provider did not ask for a new sign-in. | Confirm and try again. If it stays, see [Confirming important actions](#confirming-important-actions). |
| `not_connected` | This account does not confirm at the provider. | Confirm with the password. |
| `needs_password` | The provider does not say when people signed in. | Set a password with the reset link that the page offers, then confirm with it. |
| `connected` | Your account is already connected. | To connect another one, disconnect first. |
| `taken` | That person is connected to another Supermetry account. | Disconnect the other account first. |
| `unavailable` | Supermetry could not reach the provider. | See the log. |
| `clock` | The clocks of the two servers differ. | Set the time on both, to within a minute. |
| `provider` | The provider's answer could not be used. | See the log. |
| `server` | An error in Supermetry. | See the log. |

### What the log says

For most failures the log has a line with `single sign-on failed` and an `error.class`. It never contains passwords, codes, tokens or email addresses. `expired`, `denied`, `rate_limited` and `setup` are not logged.

| `error.class=` | What to do |
|---|---|
| `client_auth` | The secret is wrong. A wrong client ID usually shows at the provider instead, see below. |
| `issuer_mismatch` | `SUPERMETRY_OIDC_ISSUER` is not exactly the provider's issuer. The hint names the usual reason, such as a missing slash at the end. |
| `blocked_address` | The provider is in a private network. Set `SUPERMETRY_ALLOW_PRIVATE_OIDC=true`. |
| `unavailable`, `timeout` | The server cannot reach the provider. Try the address from inside the container or on the server; check the name, the firewall and the certificate. The log does not say when the certificate is the reason; see [A private certificate authority](#a-private-certificate-authority). |
| `redirect` | The provider answers with a redirect. Use its final address as the issuer, for example `https` instead of `http`. |
| `metadata`, `keys`, `signature` | The provider offers no settings Supermetry can use. With `error.status=404`, check the issuer address: its path is probably wrong. Otherwise, the provider needs a client secret and a public signing key, for example RS256. |
| `clock` | The clocks differ; `error.skew_seconds` says by how much. Keep them within a minute of each other. |

If the provider itself shows an error about the redirect address, compare it with `redirect_url` in the log of Supermetry. If it shows an error about the client, check `SUPERMETRY_OIDC_CLIENT_ID`. Supermetry logs nothing in these cases, because the provider does not send the person back.

### A private certificate authority

If your own certificate authority signed the provider's certificate, Supermetry must trust that authority. Mount its certificate (PEM) into the container and name it in `SSL_CERT_FILE`. In your Compose file, add these lines to the service `supermetry`:

```yaml
services:
  supermetry:
    environment:
      SSL_CERT_FILE: /etc/supermetry-ca.pem
    volumes:
      - ./my-ca.pem:/etc/supermetry-ca.pem:ro
```

If the installer wrote your Compose file, it now counts as edited: the next time you run the installer, it stops before any change and explains how to go on. With `--replace-compose` it writes its own file without these lines, so add them again afterwards; until then, signing in through the provider fails.

The file must be readable for every user, because Supermetry does not run as root. The public authorities in the image stay trusted. For a binary install, add the certificate to the trusted certificates of the system and restart Supermetry.

## What is stored

For each connected account Supermetry stores:

- the provider's address (issuer) and the ID it gave the person (subject),
- when the account was connected and last used to sign in.

It does not store the provider's tokens, the person's groups or profile picture. When someone accepts an invitation, the new account gets the invited address and the name from the provider. The address shown after connecting is not stored.

The connection is deleted when you disconnect or delete the account. To recognize an answer that was already used, Supermetry also keeps a random value, without any link to the person, and deletes it within about a day.

Connecting, disconnecting and signing in are in the audit log, without the ID or the address at the provider.
