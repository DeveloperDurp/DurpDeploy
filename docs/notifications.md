# Notifications

Discord limits message content to 2,000 characters.
For longer messages, DurpDeploy sends a short summary and attaches the complete message as `deployment-notification.txt`.
The attachment preserves all release provenance fields.

Deployment start, success, and failure events appear at `/admin/notifications`.
External delivery uses project settings or administrator-managed global channels:

- Project events: **More ▾ → Notifications** in the project sub-navigation.
- System events, including backup and agent health: `/admin/notifications/settings`.
- SMTP transport: server environment variables, shared by email delivery.

## Delivery channels

Create the provider credential, enter the settings below, and save the changes.

Slack and Discord webhook URLs and Gotify tokens are write-only, including for administrators.
Project and global settings show whether each credential is configured.
The server retains each credential for notification delivery.

Leave a credential field blank to keep its stored value.
For Gotify, this requires an unchanged server URL.
If you change or remove the URL, enter a replacement token or the server clears the saved token.
Enter a new value to replace it.
Select **Clear credential** to remove it.
Email recipients and Gotify server URLs remain readable.

Use comma-separated bare email addresses for `notify_emails`.
Empty entries are ignored.
Control characters and invalid addresses return `422` without changing saved settings.
This validation also applies when SMTP is disabled.
The SMTP client rejects CR/LF recipients before sending message data.

Notification URLs require HTTP or HTTPS and a public destination.
Save-time checks reject local names, blocked IP literals, zone identifiers, and ambiguous numeric hosts.
These checks also reject `host.containers.internal` and case or root-dot variants.
Use canonical IP literals instead of integer, shortened, octal-looking, or hexadecimal forms.
Save-time checks do not resolve DNS names.
Delivery checks every resolved IP before dialing a checked address.

API responses return empty credential fields and corresponding `*_configured` Boolean fields.
Blank or omitted credential fields preserve stored values in `PUT` requests.
Gotify tokens require an unchanged `gotify_url`.
An omitted, empty, or whitespace-only `gotify_url` disables the destination and clears its token unless you supply a replacement.
URL comparisons use exact strings after trimming surrounding whitespace.
Case, port, path, escaping, query, and trailing-slash changes require a replacement token.
Delivery skips Gotify when its URL or token is absent.
Set `clear_slack_webhook_url`, `clear_gotify_token`, or `clear_discord_webhook_url` to `true` to clear that credential.
A clear flag takes precedence over a replacement value.
Delivery history shows failure status without credential-bearing provider errors, including retained historical errors.

| Channel | Settings |
| --- | --- |
| Email | Comma-separated recipient addresses; SMTP must be configured on the server |
| Slack | Incoming Webhook URL |
| Discord | Channel webhook URL from **Integrations → Webhooks** |
| Gotify | Server URL and application token |

## SMTP

| Variable | Purpose |
| --- | --- |
| `DURPDEPLOY_SMTP_HOST` | Hostname; required to enable email |
| `DURPDEPLOY_SMTP_PORT` | Port; required with the hostname, no default |
| `DURPDEPLOY_SMTP_FROM` | Sender address |
| `DURPDEPLOY_SMTP_USER` | Username, when authentication is required |
| `DURPDEPLOY_SMTP_PASS` | Password, when authentication is required |

The Go SMTP client attempts STARTTLS when the server advertises it.
SMTP delivery has a 10-second total timeout, including connection and TLS negotiation.
Cancellation closes the connection.
TLS certificate verification remains enabled.
If STARTTLS is unavailable, unauthenticated SMTP delivery uses plaintext.
Without STARTTLS, authentication is permitted only for `localhost`, `127.0.0.1`, and `::1`.
Successful plaintext delivery shows `ok: sent without TLS` with a warning badge in `/admin/notifications`.
The `GET /api/v1/admin/notifications` response includes the same status in `results`.
Failed TLS negotiation stops delivery without a plaintext retry.
Keep passwords, tokens, and webhook URLs out of source control.

## Delivery history

Administrators inspect delivery status at `/admin/notifications`:

- **Success:** the provider accepted the message.
- **Warning:** the SMTP provider accepted the message without TLS.
- **Failed:** delivery returned an error; inspect the row details.
- **Skipped:** the channel or required SMTP configuration is absent.

Notification delivery remains best effort and does not change the deployment result.
If project or global settings cannot be loaded, the server skips delivery and records a generic failed status.
A successful settings lookup with a disabled channel still records `skipped`.

Inspect server warnings named `load notification settings failed` and `write notification history failed`.
Each warning identifies the event type and deployment, project, and environment IDs.
Settings warnings also identify the project or global scope.
The warnings omit driver errors, event messages, destinations, and credentials.
If a history insert fails, the warning remains available even though no history row was saved.
