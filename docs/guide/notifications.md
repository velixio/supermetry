# Notification channels

Organization owners and admins can create notification channels under **Organization settings → Notifications**. Editors can use configured channels when creating site alerts, but cannot change credentials. Viewers cannot read channels.

Creating a channel does not subscribe it to existing alerts. Add it explicitly to each alert that should use it. Disabling a channel pauses automatic delivery without removing it from alert rules. The **Send test** action is manual and remains available while a channel is disabled so its configuration can be checked before enabling it.

**Send test** sends an example of an alert rule message through the channel, with your message template if you saved one. The preview under **Message templates** shows the same text. A webhook channel gets a JSON test with `"alert": "traffic_spike"` and `"test": true` instead; real alerts have no `test` field.

## Messages and templates

Without a template of your own, each alert sends a text that fits what happened. These messages have no link previews in Slack, Discord and Telegram.

A template under **Organization settings → Notifications → Message templates** replaces that text for every alert on this type of channel. Links in it get previews as the chat service decides. An email template without a subject gets the subject of the standard message.

A template can contain:

- text and the variables that **Message templates** lists, such as `{{.issue_title}}`;
- a variable with another text if it is empty: `{{or .release "unknown"}}`;
- a text only if a variable is not empty: `{{and .release "This release is known."}}`;
- conditions with `if`, `else if`, `else` and `end`: `{{if eq .severity "critical"}}Critical: {{end}}{{.rule_name}}`. A condition is a variable, a comparison with `eq`, `ne`, `lt`, `le`, `gt` or `ge` of variables and texts in quotes, or `and`, `or` and `not` of these. All values are texts, so `gt .value "100"` compares letters, not numbers.

Anything else, for example `range`, `with`, `printf` or a pipe, cannot be saved. If a template that was saved earlier contains it, alerts send the standard text with a note instead. The same happens when a template gives no text for an alert, or an email template no subject.

A long message is cut at the end instead of refused: after 2,000 characters for Discord, which takes no more, and after 4,096 bytes for a customized template on any channel. It is never cut inside a link. A template that is too long with the example data of the preview cannot be saved.

## Telegram

Supermetry uses Telegram's HTTPS Bot API `sendMessage` method at the fixed `api.telegram.org` endpoint. It sends plain text only; alert text is limited to Telegram's 4,096-character maximum. Supermetry does not accept a custom Telegram API URL.

1. Create or choose a bot with [BotFather](https://core.telegram.org/bots/features#botfather) and copy its token.
2. Add the bot to the target chat or channel and grant it permission to post there.
3. Find the destination's numeric chat ID, including the leading minus sign for groups and channels, or use a public channel username such as `@example_alerts`.
4. In Supermetry, add a **Telegram** channel, enter a descriptive name, bot token, and chat ID or channel username.
5. Leave the channel disabled, save it, and use **Send test**. Enable it only after the test succeeds, then select it on the intended site alerts.

The bot token is encrypted with `SUPERMETRY_SECRET_KEY` using the same authenticated secret storage as other notification credentials. It is write-only: the API and UI report only that a token is configured. Leaving the token field blank while editing keeps the current token; entering a new token replaces it. Tokens are not included in logs, audit metadata, errors, or exports. Back up `SUPERMETRY_SECRET_KEY`; changing or losing it makes saved notification credentials unreadable.

Telegram puts the bot token in the request URL path. Supermetry therefore uses a dedicated client, never returns underlying HTTP errors, never follows redirects, and never includes the URL or Telegram response description in errors or logs. Requests time out after five seconds and honor cancellation.

Supermetry retries only when Telegram explicitly rejects a request with HTTP 429 and supplies `parameters.retry_after`. The wait and attempt count are bounded. Network errors, timeouts, redirects, malformed responses, and server errors are not retried because the message may already have been accepted.

See the official [Bot API request format and response model](https://core.telegram.org/bots/api#making-requests), [`sendMessage` parameters](https://core.telegram.org/bots/api#sendmessage), and [`ResponseParameters.retry_after`](https://core.telegram.org/bots/api#responseparameters).

## Delivery failures

A failed test returns a safe message asking the manager to verify the credentials and destination. Automatic delivery attempts every enabled channel independently; one failing destination does not prevent the remaining destinations from being attempted. Failures increment the existing alert-delivery health counter and log only the alert ID, channel ID, channel kind, and a sanitized error.

## Transactional email

When SMTP is configured, Supermetry sends these emails. Each one is a multipart message (HTML and plain text) built from one shared layout: brand bar and logo, a small label and heading, a details panel (account, time, expiry), one button with the link printed in full under it, and a footer with Dashboard, Docs and Privacy links and the reason you received it. The welcome email adds a three-step get-started list. Clients that honor `prefers-color-scheme` get a dark version.

| Email | Subject | Sent when |
|---|---|---|
| Password reset | Reset your Supermetry password | Someone requests a reset. The link works once and expires in 1 hour. |
| Invitation | You are invited to join {organization} on Supermetry | A member invites an address. Names the organization, who invited, the role, and the 7-day expiry. Once sent, it replaces an open invitation to the same address in that organization. |
| Welcome | Welcome to Supermetry | Once, after an account is created by signup or by accepting an invitation, also through the sign-in provider. Sent in the background; a slow or failing mail server never delays or fails the request. |
| Confirm new email | Confirm your new Supermetry email | A user changes their address. Sent to the new address, valid for 1 hour. |
| Email changed | Your Supermetry email was changed | After the change is confirmed. Sent to the old address. |
| Single sign-on connected | Single sign-on was connected to your Supermetry account | An account was connected to a person at the sign-in provider. Sent to the account's address. Names the provider and the time, not the person's address there. With `SUPERMETRY_PASSWORD_SIGNIN=false` it says that a password only confirms important actions. |
| Single sign-on disconnected | Single sign-on was disconnected from your Supermetry account | The person or an administrator disconnected the account. Says so if it was an administrator, and how to sign in from now on. |
| Deletion notices | {name} is scheduled for deletion on {date} | When a site or organization is deleted, and again 3 days before it is purged. |
| Scheduled reports | {site} - {cadence} report | On each report subscription's schedule. |

Scheduled reports compare visitors and pageviews with the previous week or month. If the previous count was zero, the report shows “no previous data to compare” in place of a percentage for that count.

Alert emails stay plain text on purpose: you can write their message templates, and Supermetry sends exactly your text. Without a template of your own, alert rules send a message that fits what happened.

The logo is loaded from `{SUPERMETRY_BASE_URL}/email-logo.png` (and `/email-logo-light.png` for clients in dark mode), public files served by the dashboard (no sign-in needed). Without a usable `SUPERMETRY_BASE_URL` the emails show a text wordmark instead. Mail clients that block remote images show the "Supermetry" alt text.

Without SMTP configured, nothing is sent: password reset and invitations show a copyable link instead, and the welcome email is skipped silently.

### Previewing the emails

```sh
SUPERMETRY_EMAIL_PREVIEW_DIR=/tmp/emails go test ./internal/platform/mail -run Preview
```

This writes every email as `.html` and `.txt` files in that directory. Set `SUPERMETRY_EMAIL_PREVIEW_BASE` (for example `http://127.0.0.1:8099`, serving `web/public`) to load the logo from a local server. Open the `.html` files in a browser and narrow the window to about 375px to check the mobile layout.
