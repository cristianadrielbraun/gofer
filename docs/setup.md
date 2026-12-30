# Setting up Gofer

**English** · [简体中文](./setup.zh-CN.md)

Everything about configuring, upgrading, and deploying Gofer. For a quick start, see the [README](../README.md).

## guides by topic

- [Raspberry Pi installation](./raspberry-pi.md): install the ARM64 release and choose the next setup steps.
- [Linux service](./linux-service.md): run Gofer under systemd and start it at boot.
- [Private network access](./lan-access.md): reach Gofer over plain HTTP on a home or office LAN.
- [HTTPS with Tailscale](./tailscale.md): provide a private HTTPS address for your devices.
- [Gmail and Google Workspace](./gmail.md): configure app passwords or Google OAuth.
- [Linux binary updates](./binary-updates.md): back up, upgrade, and roll back an installation.

## auth modes and storage

Gofer runs in `personal` mode by default: one protected profile with multiple mailboxes. Choose `GOFER_AUTH_MODE=managed` for multiple users with separate administrator accounts. Both modes guide you through first-run setup using a token printed in the terminal. `GOFER_AUTH_MODE=open` has no login and is intended for local use. See [`.env.example`](../.env.example) for configuration options.

Managed mode keeps each user's mail, contacts, Calendar and preferences in a separate SQLite database. Authentication and installation settings stay in the central database. New installations initialize this layout automatically.

In managed mode, people can also sign in with the address and password of one of their mail accounts, once an administrator turns it on. See [signing in with a mail account](./mail-sign-in.md).

Upgrading a managed installation from before 0.5.0, or switching an existing open or personal installation to managed mode? Gofer converts the database on the first start, one way only. Read [pre-0.5.0-migration.md](./pre-0.5.0-migration.md) and back up first.

## accounts

Generic IMAP/SMTP accounts need no OAuth application credentials. Gmail currently requires your own Google client ID and secret. See [Gmail and Google Workspace](./gmail.md) for Google OAuth setup and the IMAP/SMTP app-password option. Outlook works without setup: Gofer has its own app registration and connects mailboxes with a device code. To use your own registration, or to hide Outlook, see the `MICROSOFT_OAUTH_` settings in [.env.example](../.env.example).

iCloud is an IMAP/SMTP account with Apple's servers filled in. Apple doesn't let other mail apps sign in with your Apple Account password, so create an app-specific password at [account.apple.com](https://account.apple.com) under **Sign-In and Security** (this needs two-factor authentication) and enter it when adding the account. Contacts and Calendar use the same login through CardDAV and CalDAV. Changing your Apple Account password revokes app-specific passwords, so you'll need to create a new one and enter it under **Edit account**. iCloud+ custom-domain addresses should work by signing in with your @icloud.com address, but haven't been tested yet. Mailbox authorization and optional Google/Microsoft application sign-in use separate clients and callbacks.

> [!NOTE]
> I plan to add a Gmail connection that doesn't require you to provide your own OAuth app credentials. First, I need to research the right way to set up a public OAuth application and complete Google's identity verification and any required app reviews. Until then, you'll need to use your own credentials as described above.

Configure Calendar under **Settings → Accounts**: enable it for an account, discover calendars, and select which ones to sync. Google and Outlook use the account's existing OAuth connection; reconnect older accounts to grant Calendar access if needed. Generic accounts can connect a CalDAV server using an HTTPS URL and server credentials, which may require an app password. iCloud accounts connect to iCloud's CalDAV server with the account's app-specific password.

## deployment precautions

For server deployments, use personal or managed authentication, serve the application through an HTTPS reverse proxy, and configure `GOFER_ADDR` and `GOFER_BASE_URL` for your deployment. The listener binds to loopback by default. Set `GOFER_TRUSTED_PROXY_CIDRS` only for your actual proxy peers; use `GOFER_ALLOWED_CIDRS` when you need to restrict client networks.

When `GOFER_BASE_URL` is an `https` address on your own domain and the standard port, Gofer tells browsers to use only HTTPS for that host name for the next year (the `Strict-Transport-Security` header). Browsers apply this to every port of the name, so if you also open something else there over plain HTTP, give Gofer a host name of its own or have your reverse proxy remove the header. To undo it in browsers that already have it, let the proxy send `max-age=0` in its place for a while. Gofer doesn't send the header for IP addresses, other ports, local names, or names from Tailscale or a dynamic DNS service.

To sign in over plain HTTP on a home or office network, see [private network access](./lan-access.md). Public addresses and host names still require HTTPS.

Gofer doesn't connect to servers on private network addresses unless they are approved. If your mail, calendar, or contacts server is on your local network, approve it under Mail security: in Settings, Security for personal and open installations, or in the admin panel in managed mode.

In managed mode, the admin panel's Mail security page can also limit the mail servers mailboxes connect to (IMAP, SMTP, JMAP, CalDAV, and CardDAV, such as `imap.example.org` or `*.example.org`) and the domains of their addresses. Gmail and Outlook are refused while the servers are limited, unless you allow them there. Mailboxes outside the lists stop connecting and are listed on that page, and you can choose people the lists don't apply to. Empty lists limit nothing.

Gofer looks up sender pictures from Gravatar, Libravatar, BIMI, and the sender domain's website icon. The last two contact servers chosen by whoever sent the mail. To keep Gofer from reaching them, set `GOFER_AVATAR_PROVIDERS=gravatar,libravatar`, or `none` to turn sender picture lookups off.

Set `GOFER_GOOGLE_FONTS=true` to let people pick text and heading fonts from the Google Fonts library under Settings, Appearance. The fonts apply to every style except Express. Gofer fetches the family list, stylesheets and font files itself, keeps them in `google-fonts/` next to the database, and serves them from its own address.

Runtime data is stored in `data/` by default. Protect the data directory, configuration, and secrets, and back them up together before upgrades. Except on Windows, Gofer creates its databases and message files so that no other user but root can read them, so make the backup as the user Gofer runs as or as root. Shared databases apply schema migrations at startup, and managed mode converts them to per-user storage as described in [pre-0.5.0-migration.md](./pre-0.5.0-migration.md). Going back to an older version may require restoring its matching backup, and the retained shared database does not include changes made after conversion. I recommend testing your providers and access setup before relying on Gofer for anything critical.

## outlook change notifications

Outlook accounts watch the folders you put under **IMAP IDLE** in **Settings → Sync and unified folders & tags** on Microsoft's IMAP server with IDLE, and get their new mail as it arrives. The other folders, calendars and contacts are checked on a schedule, and more often while Gofer is open. Accounts connected before Gofer asked for IMAP access have to be reconnected once, from their ⋮ menu, before their folders can be watched. If your installation is reachable from the internet over HTTPS, Microsoft can instead tell Gofer about changes in any folder as they happen. Set `GOFER_OUTLOOK_WEBHOOKS=true` and Gofer subscribes each Outlook account that receives mail, renews the subscriptions in the background, and syncs an account when Microsoft reports a change. This needs:

- Personal or managed authentication.
- A `GOFER_BASE_URL` on a public host name or address, served over HTTPS with a certificate Microsoft trusts. Self-signed certificates and private addresses don't work. If Gofer itself should stay on your network, leave `GOFER_BASE_URL` as it is and set `GOFER_OUTLOOK_WEBHOOK_URL` to a public HTTPS address that your proxy or tunnel sends to Gofer's `/webhooks/outlook`, such as `https://hooks.example.com/webhooks/outlook`. Without a path, `/webhooks/outlook` is added. Gofer accepts that host name only for the webhook, so it doesn't open the rest of Gofer to the internet. After you change it, Gofer subscribes at the new address when it restarts, and the old subscriptions run out within a few days.
- `/webhooks/outlook` reachable from the internet without signing in. If your reverse proxy adds its own login or an IP allowlist, exempt this path. Gofer only accepts notifications signed for one of its own subscriptions.
- `GOFER_OUTLOOK_WEBHOOKS_SKIP_ALLOWED_CIDRS=true` if you set `GOFER_ALLOWED_CIDRS`, so Microsoft's servers can reach that path. Gofer logs a warning at startup when it's missing.

To check the path from outside your network, run `curl -X POST 'https://your-host/webhooks/outlook?validationToken=hello'`, with your `GOFER_OUTLOOK_WEBHOOK_URL` if you set one; it should print `hello`. Gofer logs `outlook webhook account=…: subscribed until …` when a subscription is made. If Microsoft can't reach Gofer, subscribing fails, Gofer tries again later, and the scheduled checks keep working meanwhile.

## docker

Images for amd64 and arm64 are published to `ghcr.io/cristianadrielbraun/gofer` with each release. The quickest start is the example [`compose.yaml`](../compose.yaml): set `GOFER_BASE_URL` to the address you'll open in your browser, then run

```sh
docker compose up -d
docker compose logs gofer   # shows the first-run setup token
```

The image differs from a plain binary in a few defaults: it runs in `personal` mode, listens on all addresses inside the container on port 8090, and keeps its data in the `/data` volume. Every setting from [`.env.example`](../.env.example) can be passed as an environment variable, or from a file with `env_file`.

The example publishes the port on `127.0.0.1` only, for an HTTPS reverse proxy on the same machine. That proxy reaches Gofer through the Docker network gateway, so set `GOFER_TRUSTED_PROXY_CIDRS: 172.16.0.0/12` to pass on the real client address. To reach Gofer from other machines without a proxy, publish `"8090:8090"` instead, and see [private network access](./lan-access.md).

The example also limits what the container can do: its file system is read-only outside `/data` and `/tmp`, it runs without extra Linux capabilities and can't gain any, and only the last 30 MB of logs are kept. If you wrote your own `compose.yaml`, copy those lines and the `gofer-tmp` volume over.

If the setup token is lost or expired, rotate it while Gofer is running:

```sh
docker compose exec gofer gofer auth setup-token rotate
```

Your mail, settings, and encryption keys all live in the volume. Back it up with Gofer stopped. `latest` follows each new release; pin a version such as `ghcr.io/cristianadrielbraun/gofer:0.30` if you'd rather choose when to upgrade. If you update images automatically, read the upgrade notes above first, and consider `GOFER_PREVENT_STORAGE_CONVERSION=true` in managed mode.

## admin panel

In managed mode, `/admin` provides user administration, invitations, security policies, and security activity. It also includes diagnostics for account sync, contacts, avatars, and provider behavior.

Invitations can also be created from the command line, for example from a script:

```sh
docker compose exec gofer gofer auth invite create --name "Ada Example" --username ada --expires-in 72h
```

It prints the enrollment address and a one-time invitation token. `--expires-in` defaults to 24 hours and can be at most 168 hours (7 days). Add `--administrator` to invite an administrator instead: they sign up at `/admin/enroll` and set up two-factor authentication the first time they sign in.

The `gofer auth` commands that change something (`invite create`, `recover`, `sessions revoke` and `setup-token rotate`) are handed to the running Gofer through a private socket next to the database, `gofer.db.control/socket`. When Gofer is stopped they change the database directly, so `docker compose run --rm gofer auth …` works too. Run them as the same user as Gofer. If the database path is too long for a socket (about 100 characters), Gofer logs that at startup and these commands need it stopped.

## lost password

If you can't sign in, get a reset token from the command line, with Gofer running or stopped:

```sh
docker compose exec gofer gofer auth recover --username ada --confirm ada
```

Without Docker, run `gofer auth recover --username ada --confirm ada` as the user Gofer runs as. `--confirm` repeats the username so a typo can't reset someone else. The command signs that person out everywhere and prints a `reset_token`, which works once and for 30 minutes.

Then, on the sign-in page:

1. Type the username, and **Forgot password?** appears.
2. Choose it, then **I already have a reset token**.
3. Paste the token and choose a new password.

In managed mode, an administrator can also issue the token from the admin console, and someone who chose **Forgot password?** shows up there as a reset request. Gofer never sends reset tokens by email.
