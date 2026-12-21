<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/readme/lucio-monogram-lit-dark.svg">
    <img src="docs/readme/lucio-monogram-lit-light.svg" width="24" height="24" alt="">
  </picture>
  Solis
</h1>
<p align="center">
  <a href="CHANGELOG.md"><img src="docs/akari.svg" width="99" height="20" alt="Akari · 灯火 — changelog"></a>
</p>
<p align="center">
  <strong>Self-hosted home inventory with QR labels.</strong><br>
  Know where your things are. Give lost items a way home.
</p>
<p align="center">
  <a href="#one-label-two-views">QR labels</a> ·
  <a href="#features">Features</a> ·
  <a href="#deployment">Deployment</a> ·
  <a href="#integrations">Integrations</a>
</p>

<picture>
  <source media="(max-width: 640px) and (prefers-color-scheme: dark)" srcset="docs/readme/home-mobile-dark.webp">
  <source media="(max-width: 640px)" srcset="docs/readme/home-mobile-light.webp">
  <source media="(prefers-color-scheme: dark)" srcset="docs/readme/home-dark.webp">
  <img src="docs/readme/home-light.webp" width="100%" alt="Solis Home with sample inventory grouped by location, a search box and filters for tags and status.">
</picture>

Solis puts your rooms, shelves and drawers on one searchable board. Packing for a trip? Drag your camera from **Workshop** to **Camera bag**. The label stays the same.

## One label, two views

<table>
  <tr>
    <td width="50%"><img src="docs/readme/camera-shelf.webp" width="100%" alt="A camera with a QR label on a workshop shelf."></td>
    <td width="50%"><img src="docs/readme/camera-train.webp" width="100%" alt="The same labeled camera left on an empty train seat."></td>
  </tr>
  <tr>
    <td valign="top"><strong>Your view</strong><br>Scan while signed in to see the camera's serial number, receipt and storage location.</td>
    <td valign="top"><strong>Finder's view</strong><br>A finder can send you a message or a pickup location without seeing your inventory.</td>
  </tr>
</table>

Print a sheet from your browser or use a [label printer](#integrations). Choose **View as finder** on any public item to [check what a scan reveals](#guest-pages-and-found-reports) before you print.

## Features

- **Search across locations.** Filter the cards on **Home** by status or tag. Search by name, model or serial number, then move several items at once.
- **Keep records together.** Sort **Assets** and track quantities, photos, receipts, warranties and custom fields. Use **Tags** to find a kit spread across several rooms.
- **Map your storage.** Nest **Locations** down to the shelf or lay out a cabinet as a grid of drawers.
- **Manage QR labels.** Create redirects to manuals in **Shortlinks**, print a batch in **Labels** and follow up on messages in **Found reports**.
- **Share a server.** Give each person a [separate inventory](#more-than-one-user). Choose English or Chinese and switch between light and dark themes.

## Deployment

Solis runs as a single Go binary with SQLite and locally served web assets. It builds without CGO, even for the original Raspberry Pi Zero.

<details>
<summary><strong>macOS and Linux</strong> · Build from source and try Solis locally</summary>

Start with Git and **[Go 1.26.1 or newer](go.mod)** in a fresh checkout.

```sh
git clone https://github.com/luciochen233/Solis.git
cd Solis
cp config.toml.example config.toml
```

In `config.toml`, set **`host = "127.0.0.1"`** under `[server]` before starting. Keep the default port `8889`. The example listens on all interfaces. A localhost `base_url` alone won't restrict access.

```sh
CGO_ENABLED=0 go build -o bin/solis .
./bin/solis --config config.toml
```

Open **[localhost:8889](http://localhost:8889)** and sign in with `admin` / `admin` for this local trial. [Change the password](#configuration) before anyone else can reach the server.

**Try your first label.** On **Home**, choose **New location**, then **New item**. Open the saved item and select **View as finder**. You'll see exactly what a stranger would see, without sending a report or printing anything.

</details>

<details>
<summary><strong>Windows</strong> · Build and run in PowerShell</summary>

In a fresh checkout, use `Copy-Item config.toml.example config.toml` in PowerShell. Before starting, set `host = "127.0.0.1"` under `[server]` for a local-only trial. The example listens on all interfaces.

```powershell
$env:CGO_ENABLED = "0"
go build -o bin/solis.exe .
.\bin\solis.exe --config config.toml
```

</details>

<details>
<summary><strong>Raspberry Pi Zero</strong> · Cross-compile for ARMv6</summary>

The [SQLite driver](go.mod) builds without CGO, so you can cross-compile without a C toolchain. On macOS or Linux, run the following from the repository root.

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=6 go build -ldflags="-s -w" -o bin/solis-armv6 .
```

On Windows, use a separate PowerShell session so the target settings stay out of later native builds.

```powershell
$env:CGO_ENABLED = "0"
$env:GOOS = "linux"
$env:GOARCH = "arm"
$env:GOARM = "6"
go build -ldflags="-s -w" -o bin/solis-armv6 .
```

Copy `bin/solis-armv6` to the Pi as `bin/solis`, along with your configured `config.toml`, `catalog.json` and, for systemd, `deploy/solis.service`.

</details>

<details>
<summary><strong>Docker</strong> · Run with the CLI or Compose</summary>

Build from a clean checkout to keep private files out of the [Dockerfile](Dockerfile)'s build context. The command sets the CPU architecture explicitly because the build stage defaults to ARM.

```sh
docker build --build-arg TARGETARCH="$(docker version --format '{{.Server.Arch}}')" -t solis .
```

Prepare `config.toml` from the template. Set a **new password hash** with `docker run --rm solis --hash-password "your-new-password"`, observing the [password precautions](#configuration). Keep `host = ""` **inside the container**. Both examples publish the port only on the host's loopback address. The non-root `solis` user must be able to read the mounted files.

With the Docker CLI, run the following from the checkout.

```sh
docker run -d --name solis -p 127.0.0.1:8889:8889 \
  -v solis-data:/app/data \
  -v "$PWD/config.toml:/app/config.toml:ro" \
  -v "$PWD/catalog.json:/app/catalog.json:ro" \
  solis
```

For Docker Compose, use the same local image, save the following as `compose.yaml` and run `docker compose up -d` instead.

```yaml
services:
  solis:
    image: solis
    ports:
      - "127.0.0.1:8889:8889"
    volumes:
      - solis-data:/app/data
      - ./config.toml:/app/config.toml:ro
      - ./catalog.json:/app/catalog.json:ro
    restart: unless-stopped
volumes:
  solis-data:
    name: solis-data
```

Both examples persist the default database and uploads in `solis-data`. To use an existing data directory, replace `solis-data:/app/data` with a writable bind mount to `/app/data`.

</details>

<details>
<summary><strong>systemd</strong> · Install the bundled Linux service</summary>

Build the native binary or copy the Pi build first. [Prepare the configuration](#configuration) before enabling the [hardened unit](deploy/solis.service). Skip `useradd` if the service account and group already exist.

```sh
sudo useradd --system --user-group --home-dir /var/lib/solis --shell /usr/sbin/nologin solis
sudo install -d /opt/solis /etc/solis
sudo install -d -o solis -g solis -m 0750 /var/lib/solis
sudo install -m 0755 bin/solis /opt/solis/solis
sudo install -m 0640 -g solis config.toml /etc/solis/config.toml
sudo install -m 0644 catalog.json /var/lib/solis/catalog.json
sudo install -m 0644 deploy/solis.service /etc/systemd/system/solis.service
sudo systemctl daemon-reload
sudo systemctl enable --now solis.service
sudo systemctl status solis.service
```

The service works in `/var/lib/solis` and writes to `/var/lib/solis/data` by default. Keep writable paths under the working directory. Use `journalctl -u solis.service` to read logs.

</details>

<details>
<summary><strong>Caddy</strong> · Serve HTTPS through a trusted reverse proxy</summary>

For a native process behind Caddy on the same host, update the existing settings below. For Docker, keep the container listener and host port binding from the Docker example above.

```toml
[server]
host = "127.0.0.1"
port = 8889
base_url = "https://inventory.example.org"
trust_proxy = true
proxy_hops = 1
```

Replace `:80` in the [Caddyfile](Caddyfile) with your hostname. Make sure Caddy can write to the configured log directory, then run `caddy run --config Caddyfile`.

Only trust headers from proxies you control. Block direct access to the backend. With `trust_proxy = false` behind a proxy, all visitors share its IP rate limit for login and MCP. Solis counts `proxy_hops` from the right of `X-Forwarded-For`. The supplied Caddyfile replaces that header with one address. Use two hops only if the proxy chain actually forwards both addresses.

</details>

## Configuration

Use the [annotated configuration template](config.toml.example) as the reference. Edit existing sections in `config.toml` and restart Solis after changes. If the default file is missing, Solis tries to copy the example on startup.

> [!IMPORTANT]
> Before sharing Solis, replace the default password, set a URL your phone can reach and review [guest access](#guest-pages-and-found-reports). Back up your data before upgrades.

<details>
<summary><strong>Set a password and prepare your first QR labels</strong></summary>

1. **Replace the default password.** Run `./bin/solis --hash-password "your-new-password"` in a private terminal and copy only the bcrypt hash into `[admin] password_hash`. The command echoes the password and a literal argument may remain in shell history. Keep the file and terminal output private.
2. **Set a stable HTTPS address** in `[server] base_url` and [configure the proxy](#deployment) before inviting anyone. Solis refuses the default password if this URL points outside localhost or loopback. Change it even if you're only sharing on a LAN.
3. **Review [guest access](#guest-pages-and-found-reports)** and test a QR code from a signed-out phone before printing a batch. A `localhost` label points back to the phone. A LAN-only address works only for people who can reach that network.

</details>

<details>
<summary><strong>Storage, limits and server defaults</strong></summary>

| Template setting | Behavior |
| --- | --- |
| `[database] path` and `[upload] dir` | SQLite lives at `./data/solis.db` and attachments at `./data/uploads`. The example sets `max_size_mb = 50` for upload requests. |
| `[server] language` | `en` for English or `zh` for Chinese. |
| `[server] read_timeout` and `write_timeout` | The example allows `5s` for reads and `10s` for writes. Adjust for slow uploads. |
| `[server] max_concurrent` | Up to 64 requests in flight. Additional requests receive HTTP 503. |
| `[admin] session_hours` | Sessions last 24 hours by default. |
| `[slugs] length` | New short codes start at four characters. The owner's saved setting in **Shortlinks** takes precedence. |

Relative paths start from the process working directory, even with `--config` (or `-c`). Keep [catalog.json](catalog.json) in that directory for the item wizard's category and brand suggestions.

</details>

<details>
<summary><strong>Backups and upgrades</strong></summary>

**Back up before starting a newer binary.** Solis migrates SQLite on startup. Stop the service and copy the complete data directory, including SQLite sidecar files and uploads, along with `config.toml` and any customized catalog. Include any storage paths you moved. For Docker, back up the data volume and mounted files.

When upgrading a single-user database, Solis assigns existing records to the owner and rebuilds the tags table as needed to preserve IDs and allow per-user tag names. Review [the owner rules](#more-than-one-user) before adding accounts.

</details>

## Guest pages and found reports

Both guest settings are **on by default**. Short item codes derive from item IDs and can be enumerated. Treat anything on these pages as public.

<details>
<summary><strong>What guests can see and how to turn public pages off</strong></summary>

| Under `[server]` | Visible to guests | Stays private |
| --- | --- | --- |
| `public_items = true` | The item's name, reference code, optional birthday (when it came into use), public note, missing flag if lost, and the owner's public contact line | Storage location, description, photo, receipt, serial number and price |
| `public_locations = true` | Location name and description | The contents of that location |

Set either option to `false` to require sign-in for those pages. Turn off `public_locations` if you only need lost-item reporting. Guests see the finder page at `/s/<slug>` without a location in the URL. Archiving an item keeps its label working. Removing it hides it from guests until restored. Removed locations are also hidden.

</details>

<details>
<summary><strong>What a finder shares and how email delivery works</strong></summary>

1. **Let the owner know** stores the time, IP address and browser information. When `trust_proxy` is enabled, available Cloudflare visitor headers can also supply an approximate area. The finder needs no account.
2. On the next screen the finder can add a message, phone number, email or a location shared through the browser. The owner can review, mark handled or delete reports under **Found reports**.

Under `[found]`, `contact` is public. Use an address you're willing to publish. The private `notify_to` address receives notifications if you configure `[smtp]` with the mail host, port, credentials and sender. Port 465 uses implicit TLS. Other non-local servers must support STARTTLS. A finder's email can be used for Reply-To.

Reports appear in Solis even without email. New reports can wait three minutes for follow-up details. Solis groups messages for the same item in ten-minute windows and limits notifications to 200 emails per day. It retries failed delivery after 15 minutes and resumes pending reports from the last seven days after a restart.

The public form validates fields and limits new reports to one per IP per minute, with a server-wide limit of one every three seconds. Solis checks CSRF tokens on form submissions and uses `Sec-Fetch-Site` and `Origin` to guard against cross-origin browser writes.

</details>

## More than one user

By default Solis has one owner. With `[[users]]`, each person gets separate items, locations, tags, links and reports. Searches, counts and MCP results stay within that inventory. Other users see only the guest view of a public link.

<details>
<summary><strong>Configure Cloudflare Access, ownership and per-user settings</strong></summary>

[Back up first](#configuration). Put `/admin` and its subpaths behind Cloudflare Access. Add the application's team domain and audience tag, then list the verified email for each account.

```toml
[admin.cloudflare_access]
team_domain = "yourteam.cloudflareaccess.com"
aud = "<admin application audience tag>"

[[users]]
email = "owner@example.org"
name = "Owner"

[[users]]
email = "second@example.org"
name = "Second user"
found_contact = "Please use the report button."
found_notify_to = "second@example.org"
```

- **Keep the owner first.** The first entry inherits all existing data. Once set, changing that email or moving another person to the top prevents startup. The admin password still signs in as the owner.
- **Access checks.** Solis verifies the signed assertion against the team's keys. With `[[users]]`, the configured addresses form the allowlist unless you specify `emails` separately. An explicit list must also include each intended user. A verified but unregistered account gets HTTP 403. For single-user Access sign-in, set `emails` explicitly.
- **Account changes.** At startup Solis adds new users with a Default Room and default tag, and updates names and contacts. Removing an entry disables that user's sign-in while retaining their records.
- **Shared settings.** Only the owner can change the global short-code length. Printer targets and Glimmer settings are shared. Short codes must be unique across users. Location slugs gain a numeric suffix on collision.
- **Reports and keys.** Each report goes to the item's owner. Per-user `found_contact` and `found_notify_to` override `[found]`. For [MCP](#integrations), add a distinct random `mcp_api_key` of at least 32 characters to an individual user block.

</details>

## Integrations

<details>
<summary><strong>Glimmer</strong> · Shorter links for QR labels</summary>

Built-in QR codes point to `<base_url>/s/<slug>`. Moving the item updates its destination without changing the code. For shorter URLs, set `provider = "glimmer"` in `[shortlinks]` and supply `glimmer_url` and a dedicated `glimmer_api_key` from [Glimmer](https://github.com/luciochen233/Glimmer)'s `[[api.keys]]`.

Solis creates the redirect on the first QR request, reuses it and updates it on a later request if the destination changes. If creation or updating fails, Solis generates the built-in code. Existing built-in labels still work at their original address. When you permanently delete an item, Solis tries to remove its Glimmer link too.

</details>

<details>
<summary><strong>Label printing</strong> · Connect a printer or try a simulated print</summary>

**Labels → Printable sheet** works from the browser without a label service. For direct printing, add a service that supports the Niimbot apps protocol. The service handles paper, fonts, layout and preview rendering.

Create an app with ID `solis` in the label service's **Apps** tab. Save the key when it is shown. Add a block per printer or service and restart Solis.

```toml
[[labels.targets]]
name = "Workshop printer"
id = "workshop"
url = "http://127.0.0.1:8768"
app = "solis"
key = "<43-character base64url key from the service>"
default = true
note_from = "public_note"
```

Use a private network address if the service runs elsewhere. Keep clocks within two minutes of each other. Over HTTP the apps protocol seals requests and responses with AES-256-GCM using keys derived from the shared key with HKDF-SHA256.

The service receives only the fields it requests from the item's name, QR link, note and optional birthday. `note_from` accepts `public_note`, `model_number`, `location`, `description` or `none`. Review the note before printing, especially if it draws from a private field. You can override it per print.

Choose **Print label** on an item or select several on **Labels**. The default target opens first, falling back to the first configured target. Check the preview and any truncation warnings. If a job is **Unconfirmed**, check the paper before retrying. Solis never automatically repeats a print. Direct printing updates **Last printed**, which you can clear to return an item to **Not printed yet**.

For a local test, configure the same disposable key on both sides and run `go run ./internal/labelprint/fakeservice/cmd -key "<test-key>"`. The [simulator](internal/labelprint/fakeservice/cmd/) listens on `127.0.0.1:8768` and prints nothing. Without a target, direct printing and MCP printer operations are unavailable.

</details>

<details>
<summary><strong>Model Context Protocol (MCP)</strong> · Search and manage inventory from an AI client</summary>

The Model Context Protocol endpoint is off by default. It supports writes, permanent deletion and physical printing as well as search. Enable it only for clients you trust.

Edit the existing section, replace the placeholder with a long random secret, then restart Solis.

```toml
[mcp]
enabled = true
api_key = "<unique random secret>"
```

Send requests to `POST /mcp` with `Authorization: Bearer <api_key>` or `X-API-Key: <api_key>`. Prefer a per-user key for individual inventories. The global key and HTTP Basic authentication with the admin credentials both grant owner access. Failed password attempts are logged and throttled by IP. Protect `/mcp` separately if you restrict `/admin`.

For OAuth-only clients, put `/mcp` behind its own Cloudflare Access application with Managed OAuth. A separate hostname lets key-based clients continue using the original endpoint. Set `team_domain`, `aud` and `emails` under `[mcp.cloudflare_access]`. With [multiple users](#more-than-one-user), omit `emails` to use the configured accounts. Solis verifies the signed token and scopes requests to the matching user.

| Tools | Usage |
| --- | --- |
| `overview` | Get status counts, location paths, tags and valid statuses. |
| `list_items` | Combine `query`, `location`, `tag` and `status`. All query words must match. Locations include descendants by default. Page with `limit`, `offset` and the returned `next_offset`. |
| `get_item` | Look up a record by `id`, `name` or `slug`. A short URL also works as the slug. |
| `create_item`, `update_item` | Supply a location path and tag names. Updates change only supplied fields and accept `add_tags` and `remove_tags`. |
| `move_items` | Move several item IDs to one destination. |
| `list_locations`, `create_location`, `update_location` | Browse full paths and nest locations by parent name or path. |
| `list_tags`, `create_tag`, `update_tag` | Browse and edit tags. |
| `delete_item`, `delete_location`, `delete_tag` | Choose `remove` (reversible default), `archive`, `restore` or `permanent`. |
| `list_label_printers`, `preview_item_label`, `print_item_label` | Choose one item by ID, slug or name, or several by `ids`. Set `printer`, `style`, `copies` or `note`. Preview returns page images without printing. |

Use `location_id`, `parent_id` or `tag_ids` to disambiguate names. Invalid filters and ambiguous matches return guidance. The server supports `initialize`, `ping`, `tools/list` and `tools/call`. See the [tool schemas](internal/server/mcp_schema.go) for all arguments.

</details>

## Contributing

When [reporting a bug](https://github.com/luciochen233/Solis/issues), include steps to reproduce, the expected result, your OS and Go version. Use fictional records in examples and redact credentials. For a pull request, add tests for changed behavior and run `go test ./...`. Check UI changes in both themes and update the [English and Chinese strings](internal/i18n/locales/) together.

<details>
<summary><strong>Project structure</strong></summary>

| Path | Responsibility |
| --- | --- |
| [main.go](main.go) · [internal/config](internal/config/) | Startup, command-line flags, TOML settings and catalog loading |
| [internal/db](internal/db/) · [schema.sql](internal/db/schema.sql) | SQLite storage, migrations and per-user queries |
| [internal/server](internal/server/) | HTTP routes, sessions, inventory workflows and MCP handlers |
| [templates](internal/server/templates/) · [static](internal/server/static/) | Go HTML templates, JavaScript, styles, fonts and brand assets |
| [internal/httpguard](internal/httpguard/) | Client IPs, rate limits, body limits and browser origin checks. Keep this code in sync with Glimmer. |
| [internal/slug](internal/slug/) · [internal/shortlink](internal/shortlink/) | Short-code generation and the Glimmer client |
| [internal/cfaccess](internal/cfaccess/) · [internal/notify](internal/notify/) · [internal/labelprint](internal/labelprint/) | Access verification, email and label services |
| `config.toml` · `data/` | Local configuration, database and uploads, ignored by Git |

</details>
