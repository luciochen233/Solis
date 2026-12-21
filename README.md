# Solis

![Solis Akari · 灯火](docs/akari.svg)

Solis is a lightweight, efficient, and reliable home asset tracking server designed specifically for minimal hardware like the Raspberry Pi Zero (ARMv6, 512MB RAM).

## Features

- **Hierarchical Asset Tracking:** Keep track of your home equipment, tools, and inventory with drag-and-drop structural movement.
- **Location & Tag Management:** Group assets by physical rooms or logical categories.
- **Shortlink Generation:** Automatically generates collision-resistant shortlinks (e.g. `s/item1`) for quick QR code access.
- **Photo & Receipt Uploads:** Store and securely serve important asset documentation.
- **Offline-First UI:** Self-contained static assets, no external CDNs required.
- **CGO-Free SQLite:** Cross-compiles beautifully to ARMv6 architectures without painful C/C++ toolchains.

---

## 🚀 Installation & Deployment Guide

This guide walks you through setting up Solis for development, local execution, and production deployment (including Systemd, Docker, and Caddy reverse proxies).

### 📋 Prerequisites

Before you begin, ensure you have the following installed:
* **Go 1.22** or higher (to compile from source)
* **Git** (to clone the repository)
* **Docker & Docker Compose** (optional, for containerized deployments)

---

### 🛠️ 1. Build and Run from Source

#### Step 1: Clone the Repository
```bash
git clone https://github.com/luciochen233/Solis.git
cd Solis
```

#### Step 2: Configure the Application
Copy the template configuration file:
```bash
cp config.toml.example config.toml
```
Open `config.toml` in your favorite editor to customize your database path, port, and security credentials (especially the admin password!).

#### Step 3: Compile and Build
Because Solis uses `modernc.org/sqlite` (a fully Go-native CGO-free SQLite implementation), you can compile it without any GCC toolchain required.

* **For Windows (Local Dev):**
  ```powershell
  $env:CGO_ENABLED="0"; go build -o solis.exe main.go
  ```

* **For Linux/macOS (Local Dev):**
  ```bash
  CGO_ENABLED=0 go build -o solis main.go
  ```

* **Cross-compile for Raspberry Pi Zero (ARMv6):**
  ```bash
  # In PowerShell:
  $env:GOOS="linux"; $env:GOARCH="arm"; $env:GOARM="6"; $env:CGO_ENABLED="0"
  go build -ldflags="-s -w" -o solis main.go

  # In Linux/macOS Bash:
  CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=6 go build -ldflags="-s -w" -o solis main.go
  ```

#### Step 4: Run the Server
Simply start the executable:
```bash
# Windows
.\solis.exe

# Linux/macOS
./solis
```
Navigate to `http://localhost:8889` in your web browser. Use the default credentials `admin` / `admin` to sign in.

---

### 🐳 2. Running with Docker

Solis is containerized for simple and isolated deployments.

#### Run with Docker CLI
To quickly run the pre-configured Solis container, execute:
```bash
# Build the image locally
docker build -t solis .

# Run the container with directory volume mapping
docker run -d \
  -p 8889:8889 \
  -v $(pwd)/data:/app/data \
  --name solis-server \
  solis
```

#### Run with Docker Compose
Create a `docker-compose.yml` file in the project root:
```yaml
version: '3.8'

services:
  solis:
    build: .
    container_name: solis
    ports:
      - "8889:8889"
    volumes:
      - ./data:/app/data
    restart: unless-stopped
```
Launch the stack in detached mode:
```bash
docker compose up -d
```

---

### ⚙️ 3. Production Configuration (`config.toml`)

Customize your application by editing the generated `config.toml` file:

```toml
[server]
host = ""                            # Listen address ("" = all interfaces; "127.0.0.1" behind a local reverse proxy)
port = 8889                          # Server port to bind to
base_url = "http://localhost:8889"    # Public URL (used for generating QR codes/shortlinks)
read_timeout = "5s"
write_timeout = "10s"
language = "en"                      # UI Language ("en" or "zh")
trust_proxy = false                  # true behind a reverse proxy (required there for per-IP rate limits)
proxy_hops = 1                       # trusted proxies in front: 1 = nginx/Caddy, 2 = Cloudflare -> nginx
max_concurrent = 64                  # in-flight request cap (503 beyond it)
public_items = true                  # guests can open an item page by URL/QR (/s/<slug>: name, public note, found report)
public_locations = true              # guests can open a location page (name and description only)

[admin]
username = "admin"
# Generate a new bcrypt hash using: ./solis --hash-password "your-password"
password_hash = "$2a$10$WXBoF7ZB7fIRl5smdGH9seqlNbXWiCS7ZbGNk0ONb9xjS8499gBpu"
session_hours = 24

[mcp]
enabled = false                         # Enable the MCP endpoint at POST /mcp
api_key = ""                            # Send as Authorization: Bearer <api_key> or X-API-Key

[database]
path = "./data/solis.db"             # Path to your SQLite DB file

[slugs]
length = 4                           # Number of characters in shortlinks

[upload]
dir = "./data/uploads"               # Upload target folder
max_size_mb = 50                     # Maximum file upload size in MB

[shortlinks]
provider = "builtin"                 # "glimmer" = item QR codes use a Glimmer short link (smaller QR)
glimmer_url = ""                     # Glimmer's API: public URL or http://127.0.0.1:<port>
glimmer_api_key = ""                 # this app's key from Glimmer's [[api.keys]]

[found]
contact = ""                         # Shown on every item's public page, e.g. "If found, email lost@example.com"
notify_to = ""                       # Email address that receives found-item reports

[smtp]                               # Outgoing mail for those reports (465 = implicit TLS, otherwise STARTTLS)
host = ""
port = 587
username = ""
password = ""
from = ""
```

> [!WARNING]
> Always change the default `password_hash` in `config.toml` before exposing your server to the internet or local networks. Solis refuses to start with the default password unless `base_url` points at localhost.

### Security notes

- **Guest pages (found items).** With `public_items = true`, someone who is not logged in and opens an item URL — typically by scanning the QR label on a lost item — sees a small card: the item's **name**, its optional **public note**, your `[found] contact` line and an **"I found this item"** button. Status, description, photos, serial numbers, prices and everything else stay private. Item slugs are short and derived from the item ID, so these cards can be enumerated; that is why they carry nothing but the name. Set `public_items = false` to require a login instead. `public_locations` does the same for location pages (name and description only) and can be `false` without affecting item pages. Removed items and locations are always hidden from guests.
- **Found reports.** With [more than one user](#more-than-one-user), each item's card shows its owner's contact and the report goes to its owner. The card has a message box (for example where the item is, or where to meet), optional phone and email fields, a **Where is the item** button that asks the finder's browser for its location and attaches it, and the main button that sends the report. A report always contains the finder's IP address and the coarse location of that IP (from Cloudflare's `CF-IPCountry` / visitor-location headers when `trust_proxy` is on); the message, contact details and GPS position are included only if the finder provides them, and the page says so. Reports are stored, listed under **Found Reports** in the admin UI (deletable) and emailed to `[found] notify_to` (if `[smtp]` is set) with the finder's email as Reply-To. The endpoint is public, so it is CSRF- and origin-checked, limited to one report per address per minute, validates every field, and paces email without dropping anything: the first report for an item is emailed at once, later ones within the next ten minutes are bundled into one follow-up email (so an item produces at most one email per ten minutes), undelivered reports are retried and survive a restart, and at most 200 notification emails go out per day (reports beyond that still appear under Found Reports).
- **Behind a reverse proxy** set `host = "127.0.0.1"`, `trust_proxy = true` and the right `proxy_hops`. With `trust_proxy = false` behind a proxy every visitor appears as the proxy's address, so the per-IP login/MCP throttles collapse into one bucket that a single client can exhaust for everyone.
- **CSRF.** State-changing requests need the per-page token *and* must come from this origin (`Sec-Fetch-Site` / `Origin` check), which also stops sibling subdomains. Non-browser clients (curl, MCP) are unaffected.
- **MCP.** Prefer the API key. Basic auth with the admin password is accepted too, which makes `/mcp` a place where that password can be guessed (failed attempts are throttled per IP and logged) — keep that in mind if the admin UI itself sits behind an extra gate such as Cloudflare Access.
- **Glimmer short links.** With `[shortlinks] provider = "glimmer"`, an item's QR code encodes a short link created through Glimmer's REST API that redirects to this server's own `/s/<slug>`. Solis uses its own application key there, which can only manage the links Solis created. The link is created the first time a QR code is requested, repointed if this server's address changes, and deleted when the item is permanently deleted. If Glimmer is unreachable the QR code falls back to the built-in link, and labels printed before the switch keep working because `/s/<slug>` never goes away.
- **Shared hardening code.** `internal/httpguard` is kept byte-identical with the copy in [Glimmer](https://github.com/luciochen233/Glimmer); change it in one repository and copy it to the other.
- A hardened systemd unit is provided in `deploy/solis.service`.

### More than one user

Several people can share one Solis without seeing each other's things. Each user has her own items, locations (with her own Default Room), tags, short links and found reports; a list, a search, a count or an MCP answer never includes anybody else's, and an id, slug or name of somebody else's row is answered exactly as if it did not exist.

```toml
[[users]]
email = "owner@example.com"     # the first entry is the owner
name = "Owner"

[[users]]
email = "second@example.com"
name = "Second"
found_contact = "If found, text the number on the back"   # optional, else [found] contact
found_notify_to = "second@example.com"                     # optional, else [found] notify_to
mcp_api_key = "<32+ random characters>"                    # optional
```

- **Signing in.** Users are told apart by the email Cloudflare Access verified, so put `/admin` behind Access and set `[admin.cloudflare_access]` (`team_domain`, `aud`). Leave its `emails` out and the users' emails are the allowlist; if you keep a list, every user must be on it too. An email Access lets through that is not a user gets a 403. The admin page shows who is signed in.
- **The owner** is the first entry. Everything that existed before users is the owner's, and the admin password, `[mcp] api_key` and MCP Basic auth sign in as the owner. Only the owner may change global settings (the short-link length); printers and Glimmer settings are shared.
- **MCP.** An OAuth client behind `[mcp.cloudflare_access]` works on the signed-in user's things; a user's own `mcp_api_key` works on hers.
- **Public pages** (`/s/<slug>`, item and location pages) stay public by slug. Somebody else, signed in or not, gets the guest view: the found card, never the record. Found reports go to the item's owner, by her `found_notify_to`.
- **Slugs are one namespace**, because they are public URLs: two users cannot have the same short-link slug, and a location whose slug is taken gets a numbered one (`default-room-1`).
- **Users are synced at each start** from the config: added, renamed, never deleted. Removing an entry stops that person signing in and keeps her data. Do not reorder the entries or put somebody else first: Solis refuses to start if the first entry's email is not the owner's.
- **The first start** after upgrading adds an owner column to every table (all existing rows become the owner's), rebuilds the tags table once so that tag names are unique per user (ids are kept), and creates each user's Default Room and default tag. Back up the database first.

### MCP Access

Solis can expose a Model Context Protocol endpoint at `POST /mcp`. Enable it in `config.toml`:

```toml
[mcp]
enabled = true
api_key = "replace-with-a-long-random-token"
```

MCP clients can authenticate with `Authorization: Bearer <api_key>` or `X-API-Key: <api_key>`. Basic auth using the configured admin username and password is also accepted.

**OAuth clients (Cloudflare Access).** Clients that can only sign in with OAuth, such as Claude's custom connectors, cannot send the API key. For those, put `/mcp` behind a Cloudflare Access application of its own with Managed OAuth turned on (a separate hostname that proxies to this server works well and leaves key-based clients on the main address alone), and set `[mcp.cloudflare_access]` (`team_domain`, `aud`, `emails`). A request that Access authenticated for that application and an allowed email is accepted without the key. The token is verified by this server against the team's signing keys, so a request that reaches the server without passing through Access gains nothing.

The tools are built so a model rarely has to look up an id first:

| Tool | What it does |
|---|---|
| `overview` | Start here: item counts by status, every location as a path with its item count, every tag, the valid statuses. |
| `list_items` | Search with `query` (all words must match), `location` (includes sub-locations), `tag`, `status`. Returns `{total, returned, next_offset, items}` with short summaries; page with `limit` / `offset`. |
| `get_item` | Everything about one item, by `id`, by the `slug` on its label (or its short URL), or by `name`. |
| `create_item`, `update_item` | Accept `location` as a name or path (`"Office / Desk shelf"`) and `tags` as names. `update_item` changes only what is sent and has `add_tags` / `remove_tags`. |
| `move_items` | Move several items to a location in one call. |
| `list_locations`, `create_location`, `update_location` | Locations carry their full `path`; `parent` can be a name or path. |
| `list_tags`, `create_tag`, `update_tag` | Tags. |
| `delete_item`, `delete_location`, `delete_tag` | `action`: `remove` (default, reversible), `archive`, `restore`, `permanent`. |
| `list_label_printers`, `preview_item_label`, `print_item_label` | Label printing (see below). Items by `id`, `slug`, `name` or several `ids`; optional `note`, `style`, `copies`, `printer`. The preview returns each page as an image. |

Ids still work everywhere (`location_id`, `tag_ids`, `parent_id`). A misspelt argument, an unknown or ambiguous location, an unknown tag or an invalid status is answered with an error that names the valid choices. `initialize` returns short usage instructions for the model, and the server answers `ping`.

### Label printing

Solis can print an item's label on a label printer through a separate label service that speaks niimbot's "apps" protocol. Solis only says what the label is about; the service decides how it looks (fields, text lengths, layout, fonts, paper) and draws the preview. Changing a label's design is done in the service, never here.

```toml
[[labels.targets]]
name = "B21 at home"        # shown in the print dialog
id = "home"                 # short handle used in URLs and MCP arguments
url = "http://100.64.0.5:8768"   # the service's apps address (niimbot: its Tailscale address, port 8768)
app = "solis"               # this application's id at the service
key = "<43-character key from the label service>"
default = true              # the target the dialog starts with (else the first one)
note_from = "public_note"   # public_note (default), model_number, location, description or none
```

Add one block per printer or service. Without a block the feature is off: no buttons, and the MCP tools answer that printing is not set up.

- **Getting the key.** In the label service's page, open the Apps tab, create the app (id `solis`, or use its "Solis" preset) and copy the key into `key`. It is shown once, when the app is created or its key is renewed. Restart Solis after editing the config.
- **What is sent.** Per label: the item's **name**, the **link** its QR code should carry (the same link Solis's own QR image uses: the Glimmer short link when `[shortlinks]` uses Glimmer, otherwise `<base_url>/s/<slug>`) and a short **note**. The note comes from the item field named by `note_from` and can be changed for one print in the dialog or with the MCP `note` argument. A field the service does not ask for is not sent. Nothing else about the item leaves Solis, and nothing about a print is stored.
- **How it travels.** Plain HTTP to the service's address, meant for a private network such as Tailscale. Every request and answer is sealed with the pre-shared key (AES-256-GCM with keys derived by HKDF-SHA256), which encrypts it and proves both sides hold the key. The two machines' clocks must agree to within two minutes.
- **In the admin UI.** An item's page has **Print label**; the items list has tick boxes and **Print labels** for several at once. The dialog shows the bitmap the service will print, its warnings (for example a note cut to fit), and after **Print** how each page ended. "Very likely printed" means the printer received everything but did not confirm the end: look at the paper before printing again. Solis never repeats a print by itself.
- **Trying it without a printer.** `go run ./internal/labelprint/fakeservice/cmd -key <key>` runs a stand-in service on `127.0.0.1:8768` that draws a mock label and prints nothing.

---

### 🖥️ 4. Running as a Systemd Service (Linux/Raspberry Pi)

To ensure Solis automatically starts up when your Raspberry Pi boots, set it up as a systemd background service.

1. **Move Binary & Config**:
   ```bash
   sudo cp solis /usr/local/bin/
   sudo mkdir -p /etc/solis
   sudo cp config.toml /etc/solis/config.toml
   ```

2. **Create a System User**:
   ```bash
   sudo useradd -r -s /bin/false solis
   sudo mkdir -p /var/lib/solis/data
   sudo chown -R solis:solis /var/lib/solis
   ```

3. **Create the Systemd Service File**:
   Create `/etc/systemd/system/solis.service`:
   ```ini
   [Unit]
   Description=Solis Home Asset Tracking Server
   After=network.target

   [Service]
   Type=simple
   User=solis
   Group=solis
   WorkingDirectory=/var/lib/solis
   ExecStart=/usr/local/bin/solis --config /etc/solis/config.toml
   Restart=on-failure
   RestartSec=5

   [Install]
   WantedBy=multi-user.target
   ```

4. **Enable & Start Service**:
   ```bash
   sudo systemctl daemon-reload
   sudo systemctl enable solis.service
   sudo systemctl start solis.service
   ```
   Check status:
   ```bash
   sudo systemctl status solis.service
   ```

---

### 🔒 5. Reverse Proxy Setup (Caddy)

If you are exposing Solis to your local network or a public domain, it is highly recommended to use Caddy as a reverse proxy to handle compression and SSL automatically.

A complete `Caddyfile` is provided in the repository root. To configure it:
1. Replace `:80` or `solis.local` in `Caddyfile` with your domain.
2. Ensure Caddy is installed on your server.
3. Start Caddy using the configuration:
   ```bash
   caddy run --config Caddyfile
   ```

---

## 📂 Project Structure

- `main.go` - Application entry point and configuration loading.
- `internal/db/` - SQLite database drivers, schema creations, and CRUD operations.
- `internal/server/` - Routing handlers, HTTP middleware, session managers, and custom static resources.
- `internal/httpguard/` - HTTP hardening shared verbatim with Glimmer (client IP, rate limits, cross-origin guard, body caps).
- `deploy/solis.service` - Hardened systemd unit.
- `internal/server/templates/` - Modern HTMX template files.
- `internal/slug/` - Clean and collision-resistant slug generators.
- `config.toml` - Core configuration specifications.
- `data/` - (Git-ignored) Local SQLite database persistence and asset upload catalog.
