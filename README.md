<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/brand/hero-dark.png" />
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/brand/hero-light.png" />
    <img src="docs/assets/brand/hero-dark.png" alt="Tersewire — Reverse-Chronological · Zero Algorithms · Self-Hosted" width="840" />
  </picture>
</p>

<p align="center">
  <img src="docs/assets/badges/go.svg" alt="Go: 1.26" />
  <img src="docs/assets/badges/react.svg" alt="React: 19 + TS" />
  <img src="docs/assets/badges/postgres.svg" alt="PostgreSQL: 16" />
  <img src="docs/assets/badges/redis.svg" alt="Cache: Redis 7 / Built-in" />
  <img src="docs/assets/badges/license.svg" alt="License: MIT" />
  <br />
  <img src="docs/assets/badges/self-hosted.svg" alt="Self-Hosted: 100% Zero SaaS" />
  <img src="docs/assets/badges/feed.svg" alt="Feed: Reverse-Chronological" />
  <img src="docs/assets/badges/algorithms.svg" alt="Algorithms: Zero" />
  <img src="docs/assets/badges/bio-links.svg" alt="Bio Links: Blocked" />
  <img src="docs/assets/badges/char-limit.svg" alt="Post Limit: 256 Chars" />
</p>

<p align="center">
  <strong>Pure reverse-chronological microblogging.</strong><br />
  Twitter/X-grade core architecture without the algorithm, ads, monetization, AI drawers, blue checks, or bio links — in one 100% self-hosted Go binary.
</p>

<p align="center">
  <a href="#why-tersewire">Why Tersewire</a> ·
  <a href="#screenshots">Screenshots</a> ·
  <a href="#baby-steps-install">Baby-Steps Install</a> ·
  <a href="#guided-setup">Guided Setup</a> ·
  <a href="#settings--superadmin-guide">Settings &amp; Superadmin Guide</a> ·
  <a href="#architecture">Architecture</a> ·
  <a href="#brand-kit">Brand Kit</a> ·
  <a href="#development">Development</a>
</p>

---

**Tersewire** (`github.com/theesfeld/tersewire` · `tersewire.com`) is a fast, 100% self-hosted microblogging engine modeled after the real non-algorithmic core of Twitter/X — **64-bit Snowflake IDs**, **Gizmoduck** user service, **Tweetypie** post hydration, **Flock** directed social graph, hybrid push/pull **Timeline Service**, Redis write-behind view buffering, and **Earlybird** real-time search — stripped of every ranking model, ad mixer, creator dashboard, verification checkmark, and external SaaS dependency.

Ship it as a **single Go binary** with an embedded React 19 SPA, self-managed private PostgreSQL + in-process Redis-compatible cache (or connect your own PostgreSQL 16 + Redis 7), a 5-step browser **`/setup`** wizard, and a 10-section live **`/admin`** Superadmin Control Panel. **Nothing phones home.**

> [!IMPORTANT]
> **100% Self-Hosted, Zero Outside Services:** Tersewire loads zero external CDNs, zero external web fonts, zero third-party avatar/image hosts, zero external analytics scripts, and zero SaaS mail/auth providers. System fonts, local disk media (`./data/media`), embedded SQL migrations, and the embedded SPA run entirely on your own hardware.

---

## Why Tersewire

Every core anti-bloat rule is enforced in the database schema, Go services, API contract, and React UI — not hidden behind a preference toggle that drifts over time.

| Guarantee | What Tersewire Enforces | Where It Lives |
|---|---|---|
| **Reverse-Chronological Only** | Every feed (`Following`, `Latest`), search result, profile tab, and notification inbox is strictly ordered by `Snowflake ID DESC` (thread replies: `id ASC`). Zero "For You" tabs, zero ranking weights, zero ML scoring. | `internal/timeline`, `internal/earlybird`, `internal/notifications` |
| **256-Character Limit** | Posts default to **256 NFC-normalized Unicode grapheme clusters** (live-configurable `64–512` via `/setup` or `/admin` with `140` / `256` / `280` / `512` presets). Emojis and CJK scripts count fairly; no essay walls or "Show more" traps. | `internal/tweetypie` + `rivo/uniseg`, `web/src/lib/text.ts` |
| **Zero Links in Bios** | The `users` table has no `website` or `url` column. Any URL, scheme, `www.`, punycode, IPv4, bare domain, or NFKC/homoglyph-obfuscated domain in a bio returns HTTP `422 BIO_LINKS_FORBIDDEN`. **Cannot be disabled.** | `migrations/001_initial.sql`, `internal/gizmoduck/bio.go`, `internal/gateway/users.go` |
| **Zero Monetization, Ads, or AI** | No ads, no promoted posts, no subscriptions, no payouts, no tips, no Grok or AI sidebars, no AI summaries, and no behavioral dwell/click telemetry. | Excluded by architecture ([ARCHITECTURE.md](docs/ARCHITECTURE.md)) |
| **Zero Blue Checks or Badges** | Zero `verified`, `blue_verified`, `badge`, or `premium` fields anywhere in SQL, JSON, or UI. Staff roles (`superadmin`, `moderator`) are strictly internal permissions, stripped by `PublicCopy()` on all public responses, and never rendered as public badges. | `migrations/001_initial.sql`, `internal/model/model.go` |
| **Plain Read-Only Counters** | Posts display plain reply, repost, like, bookmark, and deduplicated 24-hour `view_count` numbers (toggleable in `/admin`). Zero reach charts, zero impression dashboards, zero creator analytics. | `internal/engagement/views.go`, `internal/model/model.go` |
| **100% Self-Hosted** | Zero external CDNs, font fetches, SaaS dependencies, or tracking beacons. Built-in private PostgreSQL + in-process cache or external PostgreSQL 16 + Redis 7, plus optional built-in ACME HTTPS. | `internal/selfhost`, `internal/media`, `internal/gateway/spa.go` |

---

## Screenshots

Every screenshot below was captured directly from a running Tersewire instance — zero mockups, zero external assets.

### Logged-Out Welcome & Home Timeline (Lights Out `#000000`)

<table>
  <tr>
    <td width="50%" align="center" valign="top">
      <img src="docs/screenshots/01-welcome.png" alt="Logged-Out Welcome Screen" width="100%" /><br />
      <sub><strong>1. Logged-Out Welcome Screen (<code>/</code>)</strong> — Full-bleed X-style hero with live customizable headline, anti-BS guarantees, and optional guest browsing.</sub>
    </td>
    <td width="50%" align="center" valign="top">
      <img src="docs/screenshots/03-home-timeline.png" alt="Home Timeline in Lights Out" width="100%" /><br />
      <sub><strong>2. Home Timeline (<code>/home</code>)</strong> — Lights Out (<code>#000000</code>) with inline 256-char composer, multi-image grids, and plain read-only counters.</sub>
    </td>
  </tr>
</table>

### Guided Setup Wizard & 256-Character Composer

<table>
  <tr>
    <td width="50%" align="center" valign="top">
      <img src="docs/screenshots/02-setup-storage.png" alt="Guided Setup Wizard Step 1: Database and Cache Engine Picker" width="100%" /><br />
      <sub><strong>3. Guided Setup Wizard Step 1 (<code>/setup</code>)</strong> — Interactive Database &amp; Cache engine picker with live <em>Test Connection</em> probes.</sub>
    </td>
    <td width="50%" align="center" valign="top">
      <img src="docs/screenshots/04-composer-limit.png" alt="256-Character Limit Composer with Red Overflow Highlight and SVG Progress Ring" width="100%" /><br />
      <sub><strong>4. 256-Character Composer</strong> — Real-time NFC grapheme counter with red overflow highlight and SVG progress ring.</sub>
    </td>
  </tr>
</table>

### Thread Detail & Clean Badge-Free Profiles

<table>
  <tr>
    <td width="50%" align="center" valign="top">
      <img src="docs/screenshots/05-thread-detail.png" alt="Thread Detail View" width="100%" /><br />
      <sub><strong>5. Thread View (<code>/:handle/status/:id</code>)</strong> — Chronological parent chain, focal post with full timestamp, and plain counter strip.</sub>
    </td>
    <td width="50%" align="center" valign="top">
      <img src="docs/screenshots/06-profile.png" alt="Profile Page for @ada" width="100%" /><br />
      <sub><strong>6. Profile Page (<code>/ada</code>)</strong> — Crisp timeline tabs (Posts, Replies, Media, Likes), zero verification badges, zero website field.</sub>
    </td>
  </tr>
</table>

### Bio-Link Blocker & Earlybird Real-Time Search

<table>
  <tr>
    <td width="50%" align="center" valign="top">
      <img src="docs/screenshots/07-bio-link-blocker.png" alt="Live Bio-Link Blocker in Edit Profile Modal" width="100%" /><br />
      <sub><strong>7. Live Bio-Link Blocker</strong> — Edit Profile modal rejects URLs &amp; domains live (<code>"Links are not allowed in bios"</code> · HTTP <code>422</code>).</sub>
    </td>
    <td width="50%" align="center" valign="top">
      <img src="docs/screenshots/08-explore-search.png" alt="Earlybird Real-Time Search" width="100%" /><br />
      <sub><strong>8. Earlybird Real-Time Search (<code>/explore</code>)</strong> — Full-text <code>tsvector</code> + <code>pg_trgm</code> search with <code>Latest</code> &amp; <code>People</code> tabs only.</sub>
    </td>
  </tr>
</table>

### Display Customization & Crisp Light Mode (`#FFFFFF`)

<table>
  <tr>
    <td width="50%" align="center" valign="top">
      <img src="docs/screenshots/09-display-themes.png" alt="Display Customization Modal" width="100%" /><br />
      <sub><strong>9. Display Customization Modal</strong> — 3 background themes, 6 accent color swatches, and 3 font sizes with a live post preview.</sub>
    </td>
    <td width="50%" align="center" valign="top">
      <img src="docs/screenshots/10-light-mode.png" alt="Light Mode Home Timeline" width="100%" /><br />
      <sub><strong>10. Light Mode (<code>#FFFFFF</code>)</strong> — High-contrast daylight palette alongside Dim (<code>#15202B</code>) and Lights Out (<code>#000000</code>).</sub>
    </td>
  </tr>
</table>

### 10-Section Superadmin Control Panel (`/admin`)

<table>
  <tr>
    <td width="33%" align="center" valign="top">
      <img src="docs/screenshots/11-admin-overview.png" alt="Superadmin Control Panel: Overview and Maintenance" width="100%" /><br />
      <sub><strong>11. Overview &amp; Maintenance</strong> — Operational metrics, live <code>pgxpool</code> utilization bar, and one-click audited maintenance tasks.</sub>
    </td>
    <td width="33%" align="center" valign="top">
      <img src="docs/screenshots/12-admin-content.png" alt="Superadmin Control Panel: Content and Media Policies" width="100%" /><br />
      <sub><strong>12. Content &amp; Media Policies</strong> — Live char-limit presets, image format toggles, EXIF stripping, and keyword/domain filters.</sub>
    </td>
    <td width="33%" align="center" valign="top">
      <img src="docs/screenshots/13-admin-network.png" alt="Superadmin Control Panel: Domain, Network and Live Proxy Config Generator" width="100%" /><br />
      <sub><strong>13. Domain, Network &amp; TLS</strong> — Domain/proxy settings + live-generated Caddy, nginx, HAProxy, and systemd snippets.</sub>
    </td>
  </tr>
</table>

---

## Baby-Steps Install

### Prerequisites

- **Machine:** Any Linux VPS, bare-metal box, macOS workstation, or Docker host (`amd64` or `arm64`).
- **Resources:** `512 MB–1 GB` RAM and `1 GB+` free disk space (more if your community uploads lots of photos).
- **Domain (Optional):** Works immediately on a raw server IP (`http://YOUR_IP:8080`) or on any bare domain (`tersewire.com`) or subdomain (`wire.yourdomain.com`).

> [!TIP]
> **First time self-hosting?** Start with **Method 1 (Linux Drop-In Installer)** on any Ubuntu/Debian/Fedora/Arch VPS. It installs Go, Node, PostgreSQL binaries, builds a single binary, sets up a hardened `systemd` service, and hands you a ready-to-click setup link in one command.

---

### Method 1: One-Command Linux Drop-In Installer (Easiest — Recommended)

**Step 1 — Connect to your server via SSH:**

```bash
ssh root@YOUR_SERVER_IP
# (or ssh ubuntu@YOUR_SERVER_IP if your VPS uses a sudo user)
```

**Step 2 — Copy and run the drop-in installer:**

*Option A — Quick start on IP & port `8080` (you can attach a domain later):*

```bash
curl -fsSL https://raw.githubusercontent.com/theesfeld/tersewire/main/install.sh | sudo sh
```

*Option B — Attach your bare domain or subdomain with built-in automatic HTTPS (zero nginx/Caddy required):*

```bash
curl -fsSL https://raw.githubusercontent.com/theesfeld/tersewire/main/install.sh | sudo sh -s -- --domain wire.yourdomain.com --auto-tls
```

<details>
<summary><strong>All <code>install.sh</code> flags &amp; what the installer creates</strong></summary>

| Flag | Default | Description |
|---|---|---|
| `--port <PORT>` | `8080` | HTTP listen port (`1..65535`). |
| `--domain <DOMAIN>` | `""` | Bare domain (`tersewire.com`) or subdomain (`wire.yourdomain.com`). |
| `--auto-tls` | off | Enable built-in ACME HTTPS on `:443` + `:80` (requires `--domain`). |
| `--data-dir <DIR>` | `/var/lib/tersewire` | Root directory for private PostgreSQL (`postgres/`), media (`media/`), ACME certs (`certs/`), and `setup-token`. |
| `--no-systemd` | off | Build and install the binary + data directory without registering a `systemd` unit. |
| `--uninstall` | off | Stop and remove `tersewire.service`, `/etc/tersewire/tersewire.env`, and `/usr/local/bin/tersewire` while **preserving your data directory**. |

The installer places the self-contained binary at `/usr/local/bin/tersewire`, its env file at `/etc/tersewire/tersewire.env`, a dedicated unprivileged `tersewire` system user, a hardened `/etc/systemd/system/tersewire.service` unit, and an isolated private PostgreSQL cluster inside `/var/lib/tersewire/postgres` (leaving any existing system PostgreSQL completely untouched).

</details>

**Step 3 — Open your one-time setup link:**

When the installer finishes and `/api/v1/health` passes, it prints a banner like:

```text
======================================================================
  Tersewire is running!
======================================================================
  Open:       http://203.0.113.10:8080/setup?token=YOUR_ONE_TIME_TOKEN
  Data dir:   /var/lib/tersewire (private PostgreSQL, media, certs)
  Binary:     /usr/local/bin/tersewire
  Config:     /etc/tersewire/tersewire.env
======================================================================
```

Paste that URL into your browser. *(Need the token again later? Run `sudo cat /var/lib/tersewire/setup-token`.)*

**Step 4 — Complete the 5-step Guided Setup Wizard:**

Follow the [Guided Setup](#guided-setup) walkthrough below to create your superadmin account and launch your instance.

**Step 5 — Day-2 server commands:**

```bash
# Check service status
sudo systemctl status tersewire

# Follow live logs
sudo journalctl -u tersewire -f

# Edit env settings (e.g. PORT, BASE_PATH, DATABASE_URL) and restart
sudo nano /etc/tersewire/tersewire.env && sudo systemctl restart tersewire

# Back up everything (private PostgreSQL + media + certs + bootstrap.json)
sudo systemctl stop tersewire
sudo tar -czf tersewire-backup-$(date +%F).tar.gz /var/lib/tersewire
sudo systemctl start tersewire

# Update to the latest version (rebuilds binary, preserves /var/lib/tersewire)
curl -fsSL https://raw.githubusercontent.com/theesfeld/tersewire/main/install.sh | sudo sh

# Uninstall service & binary (preserves /var/lib/tersewire safely)
curl -fsSL https://raw.githubusercontent.com/theesfeld/tersewire/main/install.sh | sudo sh -s -- --uninstall
```

---

### Method 2: One-Command Docker Compose

Boots three healthchecked containers — **`tersewire`**, **`postgres:16-alpine`** (tuned for high concurrency), and **`redis:7-alpine`** (with AOF persistence) — backed by three named volumes (`tersewire_pgdata`, `tersewire_redis`, `tersewire_data`). Zero `.env` editing required.

**Step 1 — Clone the repository:**

```bash
git clone https://github.com/theesfeld/tersewire.git
cd tersewire
```

**Step 2 — Start the stack:**

```bash
docker compose up -d
```

**Step 3 — Grab your one-time `/setup` URL:**

```bash
docker compose logs tersewire
# Or read the token directly from the persistent /data volume:
docker compose exec tersewire cat /data/setup-token
```

**Step 4 — Open in your browser:**

Visit **`http://<your-host>:8080/setup?token=<TOKEN>`** and finish the [Guided Setup](#guided-setup) wizard.

**Step 5 — Updating & backing up Docker volumes:**

```bash
# Update to latest code
git pull && docker compose up -d --build

# Logical PostgreSQL backup
docker compose exec -T postgres pg_dump -U tersewire tersewire > tersewire-db-$(date +%F).sql

# Back up uploaded media & local state (/data volume)
docker run --rm -v tersewire_tersewire_data:/data -v "$PWD":/backup alpine \
  tar -czf /backup/tersewire-data-$(date +%F).tar.gz -C /data .
```

---

### Method 3: Zero-Config Single Binary (Run Anywhere Locally)

Want to test or host Tersewire with **zero Docker and zero pre-configured databases**?

**Step 1 — Build the single self-contained binary** *(requires Go 1.24+ and Node.js 20+ / pnpm)*:

```bash
git clone https://github.com/theesfeld/tersewire.git
cd tersewire
make build
```

This compiles `web/` with Vite and embeds the entire React SPA into `./bin/tersewire` via `-tags embedweb`.

**Step 2 — Start Tersewire:**

```bash
./bin/tersewire
```

**Step 3 — Pick your storage engines live in `/setup`:**

Because neither `DATABASE_URL` nor `REDIS_URL` is set (and no `./data/bootstrap.json` exists yet), Tersewire boots immediately in **Pre-Boot Bootstrap Mode** and prints a one-time link to **`http://localhost:8080/setup?token=<TOKEN>`**.

Inside Step 1 of `/setup`, pick:
- **Database:** **Self-Managed Private PostgreSQL** (automatically initializes an isolated Postgres cluster in `./data/postgres`) *or* **External PostgreSQL** (paste any `postgres://...` DSN and click **Test Connection**).
- **Cache:** **Built-in In-Process Cache** (zero-setup embedded Redis-compatible engine) *or* **External Redis 7** (paste any `redis://...` URL and click **Test Connection**).

When you click **Launch** on Step 5, Tersewire persists `./data/bootstrap.json`, runs embedded SQL migrations, creates your superadmin account, and **atomically hot-swaps the live HTTP router with zero process restart.**

---

### Domain, Subdomain & Reverse Proxy Baby Steps

Tersewire works identically on a **bare domain** (`tersewire.com`), any **subdomain** (`wire.yourdomain.com`), or a **subpath** (`yourdomain.com/social`).

**Step 1 — Point your DNS record:**

At your domain registrar or DNS host, add an **`A` record** (and optional **`AAAA`** for IPv6) pointing your domain or subdomain to your server's public IP address:

| Type | Host / Name | Value | TTL |
|---|---|---|---|
| `A` | `@` *(bare domain)* or `wire` *(subdomain)* | `YOUR_SERVER_IP` | Auto / 300 |

**Step 2 — Choose how you want to serve HTTPS:**

#### Option A: Built-In Automatic HTTPS (`--auto-tls`) — Zero Web Server Needed

Make sure ports `80` and `443` are open in your firewall (`ufw allow 80,443/tcp`), then install or reconfigure with:

```bash
curl -fsSL https://raw.githubusercontent.com/theesfeld/tersewire/main/install.sh | sudo sh -s -- --domain wire.yourdomain.com --auto-tls
```

Tersewire handles ACME TLS certificates automatically, stores them in `/var/lib/tersewire/certs`, redirects HTTP `:80` to HTTPS `:443`, and sets `COOKIE_SECURE=true`.

#### Option B: Caddy (6 Lines, Automatic HTTPS)

Copy `deploy/Caddyfile.example` to `/etc/caddy/Caddyfile` and replace the hostname:

```caddyfile
wire.yourdomain.com {
	reverse_proxy 127.0.0.1:8080 {
		flush_interval -1
	}
}
```

Then reload Caddy (`sudo systemctl reload caddy`) and toggle **Behind Reverse Proxy (`trust_proxy`)** + **Force HTTPS Cookies** in `/admin` -> **Network & TLS**.

#### Option C: nginx (With Zero-Buffering SSE)

> [!WARNING]
> **Critical for nginx:** Server-Sent Events (`/api/v1/stream`) **must** have `proxy_buffering off` and `add_header X-Accel-Buffering no` or live timeline/notification updates will stall until the buffer fills. Use the exact block below (full template in [`deploy/nginx.conf.example`](deploy/nginx.conf.example)):

```nginx
upstream tersewire_backend {
    server 127.0.0.1:8080;
    keepalive 32;
}

server {
    listen 443 ssl http2;
    server_name wire.yourdomain.com;

    ssl_certificate     /etc/letsencrypt/live/wire.yourdomain.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/wire.yourdomain.com/privkey.pem;
    client_max_body_size 12m;

    # Dedicated Server-Sent Events (SSE) endpoint — zero buffering
    location = /api/v1/stream {
        proxy_pass http://tersewire_backend;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Forwarded-Host $host;

        proxy_buffering off;
        proxy_cache off;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
        chunked_transfer_encoding off;
        add_header X-Accel-Buffering no;
    }

    location / {
        proxy_pass http://tersewire_backend;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Forwarded-Host $host;
    }
}
```

Enable **Behind Reverse Proxy (`trust_proxy`)** and **Force HTTPS Cookies** in `/admin` -> **Network & TLS** (or `TRUST_PROXY=true` & `COOKIE_SECURE=true` in `/etc/tersewire/tersewire.env`).

#### Option D: Subpath Deployment (`/social`)

1. Set `BASE_PATH=/social` in `/etc/tersewire/tersewire.env` (or `docker-compose.yml`) and restart Tersewire.
2. Proxy the subpath with Caddy (`handle /social* { reverse_proxy 127.0.0.1:8080 { flush_interval -1 } }`) or nginx (`location /social/` + `location = /social/api/v1/stream`).
3. Visit `/admin` -> **Network & TLS** to copy pre-filled **Caddyfile**, **nginx**, **HAProxy**, and **systemd** configs tailored automatically to your exact domain, `BASE_PATH`, and upload size limit!

---

### Optional Demo Seed Accounts

Whether you enable **Starter Content** in `/setup` Step 4 or run `make seed` locally (or `go run ./cmd/seed --reset` to wipe & reseed), Tersewire creates **8 accounts**, **32 chronological posts**, threads, quotes, reposts, notifications, and **24 locally generated PNG images** (zero external downloads).

All seeded accounts share the password **`tersewire-demo`** (sign in with handle or email):

| Handle | Display Name | Role / Notes |
|---|---|---|
| `@ada` | Ada Lovelace | Internal **`superadmin`** when seeded via `make seed` (follows 6 accounts; leaves `@ren` unfollowed so **Following** and **Latest** differ) |
| `@linus` | Linus Lindqvist | Systems & profiling posts |
| `@karen` | Karen Okafor | PostgreSQL internals & query planner posts |
| `@diego` | Diego Morales | Typography & editorial grid posts |
| `@maya` | Maya Chen | Transit & chronological feed posts |
| `@samir` | Samir Patel | Distributed systems & hardware posts |
| `@claire` | Claire Beaumont | Open-source tooling & design posts |
| `@ren` | Ren Takahashi | Unfollowed by `@ada` by default (shows up in **Latest** / **Explore**) |

---

## Guided Setup

On first boot, Tersewire locks down public signup and walks you through a **5-step Guided Setup Wizard** at **`/setup`** protected by a single-use cryptographic setup token (auto-filled when you click the printed `/setup?token=...` link).

| Step | Wizard Tab | What You Configure |
|---|---|---|
| **Step 1** | **Storage** | Confirm or paste your one-time **Setup Token**. Choose **Database** (*Self-Managed Private PostgreSQL* or *External PostgreSQL* with live **Test Connection** probe reporting Postgres version & latency) and **Cache** (*Built-in In-Process Cache* or *External Redis 7* with live **Test Connection** probe). |
| **Step 2** | **Superadmin** | Create the first operator account (`Display name`, `@handle`, `Email`, `Password`). This account receives the internal `superadmin` role for `/admin` — never displayed as a public badge. |
| **Step 3** | **Domain** | Set **Instance name**, **Welcome headline**, **Public domain / subdomain**, **Canonical public URL**, deployment mode (*Behind Reverse Proxy (nginx / Caddy)*, *Direct Standalone*, or *Local / LAN*), **Post character limit** (`64–512`, presets `140` / `256` / `280` / `512`), **Registration mode** (`Open`, `Invite-only`, or `Closed`), and **Allow guest browsing**. |
| **Step 4** | **Starter** | Toggle **Seed Starter Timeline** ON to populate the 8 demo accounts & 32 chronological posts immediately, or OFF to launch a completely blank instance. |
| **Step 5** | **Launch** | Review every setting alongside Tersewire's 5 locked core guarantees and click **Launch**. Tersewire persists `bootstrap.json`, runs embedded migrations, promotes your superadmin account, **hot-swaps to live mode with zero restart**, and signs you straight into `/home`. |

> [!NOTE]
> Once completed, `/setup` is permanently sealed (returning `409 SETUP_COMPLETED` on API calls and redirecting browsers to `/home`). Every runtime setting remains editable live at any time inside `/admin`.

---

## Settings & Superadmin Guide

### User Settings (`/settings`), Display & Safety

Every signed-in (or guest, where permitted) user can personalize their view and control safety lists with zero tracking:

1. **Display Customization (`/settings` -> *Customize* or left-rail *Display*):**
   - **Background Theme (3 modes):** `Light` (`#FFFFFF`), `Dim` (`#15202B`), or `Lights out` (`#000000`, default). First-time visitors inherit the instance default theme configured by the superadmin.
   - **Accent Color (6 swatches):** `Blue` (`#1D9BF0`), `Yellow` (`#FFD400`), `Pink` (`#F91880`), `Purple` (`#7856FF`), `Orange` (`#FF7A00`), `Green` (`#00BA7C`).
   - **Font Size (3 steps):** `Compact` (`14px`), `Default` (`15px`), `Large` (`17px`).
   - All display changes preview live on a sample post card and save immediately to the browser.
2. **Muted & Blocked Accounts (`/settings`):**
   - View every account you have muted or blocked and click **Unmute** or **Unblock** at any time.
   - Blocking an account atomically removes mutual follows in FlockDB and suppresses both accounts from each other's feeds, replies, search, and notifications.
3. **Editing Your Profile (`/:handle` -> *Edit profile*):**
   - Update display name, bio (enforcing live `max_bio_chars`, default `160`), location, avatar, and header banner.
   - **Bio-Link Blocker:** Typing any URL or domain into your bio triggers an immediate live warning and HTTP `422 BIO_LINKS_FORBIDDEN` (`"Links are not allowed in bios"`). There is intentionally no website field.
4. **Reporting Posts & Accounts:**
   - Open the `···` menu on any other user's post -> **Report post**, or on another profile -> **Report @handle**.
   - Select a reason (`Spam`, `Harassment`, `Impersonation`, `Illegal content`, or `Other`) and optional details (up to 500 characters). Reports appear immediately in the staff **Moderation Queue**.
5. **Account & Guarantees Card & Instance Rules (`/settings` & `/rules`):**
   - Displays the live server invariants (`Feed order`, `Post limit`, `Bio links`, `Media per post`, `Algorithms / Monetization / Badges: None`), a link to **`/rules`** whenever custom rules are published, a staff shortcut card to **`/admin`** for superadmins/moderators, and **Log out**.

#### Keyboard Shortcuts

Press **`?`** anywhere outside a text input to open the built-in Keyboard Shortcuts modal.

| Category | Key | Action |
|---|---|---|
| **Navigation** | `j` / `k` | Focus next / previous post |
| | `Enter` or `o` | Open focused post thread |
| | `/` | Focus search input |
| | `.` | Load pending new posts & scroll to top |
| | `g` then `h` | Go to Home |
| | `g` then `e` | Go to Explore |
| | `g` then `n` | Go to Notifications |
| | `g` then `b` | Go to Bookmarks |
| | `g` then `p` | Go to Profile |
| **Actions** | `l` | Like / unlike focused post |
| | `t` | Repost / quote focused post |
| | `r` | Reply to focused post |
| | `b` | Bookmark / unbookmark focused post |
| **Composer** | `n` | Open new post composer |
| | `Cmd/Ctrl` + `Enter` | Submit active post or reply |
| | `Esc` | Close topmost modal, popover, or blur input |
| | `?` | Toggle keyboard shortcuts modal |

---

### Superadmin Control Panel Reference (`/admin`)

Access **`/admin`** via **Settings -> Open Superadmin Console** (or directly at `/admin?tab=<section>`).

- **Roles & Access Control:**
  - **`superadmin`** — Full access to all **10 tabs** below.
  - **`moderator`** — Access exclusively to the **Moderation** tab (cannot read or modify instance settings, invites, accounts, SMTP, or audit logs).
  - **`user`** — Standard account; receives `403` on all `/api/v1/admin/*` routes.
- **Live Hot-Reload (Zero Restarts):** Saving any policy section persists immediately to PostgreSQL (`instance_settings.config_json`), pushes updated `ServerConfig` to connected clients, and hot-reloads active server guards (character limit, global RPS rate limiter, live IP blocklist/allowlist, reverse-proxy trust, blocked keywords/domains, media caps, guest browsing gate, global Latest tab, and plain view counters) with **zero restart**.
- **Locked Core Invariants:** Two rules are intentionally locked and displayed with read-only notices inside `/admin`: **Bio links are strictly forbidden** (`Content & Media`) and **Feed order is strictly reverse-chronological (`Snowflake ID DESC`)** (`Timeline`).

---

#### 1. `Overview` — Overview & Maintenance (`/admin`)

Strictly operational server telemetry — **zero user reach or engagement analytics.**

- **Operational Cards:** `Total Users`, `Active Posts`, `Open Reports` (clickable badge jumping straight to Moderation Queue), `Media Disk Usage` (file count + bytes), `Database & Cache` (embedded vs external engine), and `Uptime & Runtime` (uptime + Go version).
- **PostgreSQL Connection Pool (`pgxpool`):** Live utilization bar showing `Acquired`, `Idle`, `Total`, and `Max` connections.
- **One-Click Maintenance Operations** *(every action is recorded in the immutable audit log)*:
  - **Flush Pending Views** — Commits buffered plain view increments from Redis/cache to PostgreSQL immediately.
  - **Rebuild Global Timeline Cache** — Repopulates the reverse-chronological global `Latest` cache directly from PostgreSQL.
  - **Prune Expired Sessions** — Purges expired opaque session tokens from PostgreSQL.
  - **Export Config JSON** — Downloads a sanitized `tersewire-config-YYYY-MM-DD.json` backup with secrets redacted (`********`).

#### 2. `Identity` — Identity & Welcome (`/admin?tab=identity`)

Customize your logged-out welcome screen (`/`), default visitor appearance, guest access, and public `/rules` page (includes a **Preview /rules** button).

| Control | Default | Range / Options | Behavior |
|---|---|---|---|
| **Instance name** | `Tersewire` | `1–60` graphemes | Shown in page headers, settings, and welcome branding. |
| **Welcome headline** | `Happening now.` | `0–120` graphemes | Primary display headline on logged-out `/`. |
| **Welcome subheadline** | `Join today. Reverse-chronological posts, zero algorithms, zero bio links.` | `0–280` graphemes | Subheadline beneath the welcome hero. |
| **Instance description** | `""` | `0–500` graphemes | Optional blurb rendered on the logged-out welcome screen. |
| **Operator contact email** | `""` | Email address | Displayed in the welcome footer and on `/rules`. |
| **Default theme** | `Lights out` | `Lights out` / `Dim` / `Light` | Applied automatically to first-time visitors with no local override. |
| **Default accent color** | `Blue` | `Blue` / `Yellow` / `Pink` / `Purple` / `Orange` / `Green` | Default accent swatch for first-time visitors. |
| **Allow guest browsing** | `On` (`true`) | Boolean toggle | When `Off`, signed-out visitors stay on `/` (and `/rules`) and must sign in to browse `/home`, `/explore`, or search. |
| **Custom `/rules` Markdown** | `""` | `0–32,000` chars | Rendered safely as pure React elements at `/rules` (zero raw HTML injection); supports headings, lists, blockquotes, `**bold**`, `*italic*`, and `` `code` ``. |

#### 3. `Network & TLS` — Domain, Network & TLS (`/admin?tab=network`)

Configure your domain, proxy trust, cookie transport, CORS origins, and generate ready-to-paste reverse-proxy configs.

| Control | Default | Options / Behavior |
|---|---|---|
| **Public domain / subdomain** | `""` | Bare domain (`tersewire.com`) or subdomain (`wire.example.com`). |
| **Canonical public URL** | `""` | Full `http://` or `https://` origin used for shareable invite links and proxy templates. |
| **Mounted Base Path** *(read-only)* | `/` | Shows active startup `BASE_PATH` environment variable (requires restart to change). |
| **Behind Reverse Proxy (`trust_proxy`)** | `Off` (`false`) | Honors `X-Forwarded-For` / `X-Real-IP` and `X-Forwarded-Proto` from Caddy, nginx, or HAProxy (hot-reloaded). |
| **Built-in Automatic HTTPS (`auto_tls`)** | `Off` (`false`) | Native ACME TLS on ports `80`/`443` when running standalone without a reverse proxy (restart required to rebind ports `80`/`443`). |
| **Force HTTPS Cookies (`Secure` flag)** | `Off` (`false`) | Always sets the `Secure` attribute on session cookies even behind TLS-terminating proxies. |
| **Session Cookie SameSite** | `Lax` | `Lax` (recommended — preserves sign-in on external links) or `Strict` (strictest CSRF isolation). |
| **Allowed CORS Origins** | *(empty)* | Comma/newline list of full origins (`https://...`). Leave blank for same-origin only. |
| **Live-Generated Deployment Configs** | `Caddyfile` / `nginx` / `HAProxy` / `systemd` | One-click **Copy snippet** pre-filled with your exact domain, `BASE_PATH`, `trust_proxy`, upload limit, and zero-buffering SSE block. |

#### 4. `Content & Media` — Content & Media (`/admin?tab=content`)

> 🔒 **Locked Invariant:** *Bio links: Strictly forbidden (core invariant)* — enforced at database, API, and frontend layers; cannot be disabled.

| Control | Default | Range / Options | Behavior |
|---|---|---|---|
| **Post character limit** | `256` | `64–512` graphemes | Quick presets (`140` / `256` / `280` / `512`) or custom value; hot-reloads composer and API validation live. |
| **Max bio length** | `160` | `1–160` chars | Dynamically updates Edit Profile modal and Gizmoduck bio validation. |
| **Max media per post** | `4` | `0–4` (`0` disables uploads) | Caps image attachments per post. |
| **Max upload size (MB)** | `10` | `1–25` MB | Per-file upload cap enforced by `internal/media`. |
| **Allowed image formats** | All `On` | `JPEG`, `PNG`, `WebP`, `GIF` | Independent format checkboxes verified via magic-byte inspection. |
| **Allow links in posts** | `On` (`true`) | Boolean toggle | Permits `http`/`https` links in post bodies (bio links remain blocked regardless). |
| **Strip EXIF & image metadata** | `On` (`true`) | Boolean toggle | Re-encodes uploaded JPEG/PNG photos to strip GPS coordinates and camera EXIF metadata. |
| **Max alt-text length** | `1000` | `0–1000` chars | Caps accessibility alt-text on media attachments. |
| **Max hashtags / post** | `10` | `0–50` (`0` = unlimited) | Limits hashtag stuffing per post. |
| **Max mentions / post** | `10` | `0–50` (`0` = unlimited) | Limits mention spam per post. |
| **Blocked keywords** | *(empty)* | Comma/newline list | Case-insensitive substring filter applied to new posts. |
| **Blocked post domains** | *(empty)* | Comma/newline list | Rejects new posts linking to matching domains or subdomains. |

#### 5. `Registration` — Registration & Invites (`/admin?tab=registration`)

| Control | Default | Range / Options | Behavior |
|---|---|---|---|
| **Registration mode** | `Open` | `Open` / `Invite-only` / `Closed` | Controls public signups immediately (`422 INVALID_INVITE` or `403 REGISTRATION_CLOSED`). |
| **Min handle length** | `3` | `1–30` chars | Minimum allowed handle length on signup. |
| **Min password length** | `8` | `6–128` chars | Minimum Argon2id password length on signup. |
| **Reserved handles** | *(empty)* | Comma/newline list | Additional handles blocked from registration (leading `@` stripped automatically). |
| **Default chronological starter follows** | *(empty)* | Comma/newline list | Handles that newly registered accounts automatically follow (strictly chronological — never algorithmic). |
| **Allowed email domains (whitelist)** | *(empty)* | Comma/newline list | When non-empty, only emails from these domains may register. |
| **Blocked email domains (blacklist)** | *(empty)* | Comma/newline list | Rejects signups from disposable or unwanted email domains. |
| **Invite Code Manager** | — | Note, `Max uses` (`1–10000`), `TTL hrs` (`0–8760`, `0 = never`) | Create single- or multi-use codes; one-click **Copy code**, **Copy link** (`/?invite=<code>`), and **Revoke**. |

#### 6. `Timeline` — Timeline & Fan-Out (`/admin?tab=timeline`)

> 🔒 **Locked Invariant:** *Feed order: Strictly reverse-chronological (`Snowflake ID DESC`)* — zero algorithmic ranking, zero "For You" tab.

| Control | Default | Range / Options | Behavior |
|---|---|---|---|
| **Celebrity fan-out threshold** | `500` | `50–10000` followers | Accounts above this follower count switch from push fan-out-on-write to pull-merge on read. |
| **Home cache depth** | `800` | `100–2000` post IDs | Redis ZSET cap per user home timeline before falling back cleanly to PostgreSQL. |
| **Global cache depth** | `2000` | `500–5000` post IDs | Redis ZSET cap for the instance-wide reverse-chronological `Latest` stream. |
| **Enable Global Latest Tab** | `On` (`true`) | Boolean toggle | Shows or hides the instance-wide `Latest` tab alongside `Following` on `/home`. |
| **Enable Plain View Counters** | `On` (`true`) | Boolean toggle | Shows or hides non-interactive, read-only view counts on posts. |
| **View dedup window (hours)** | `24` | `1–168` hours | Deduplication window per viewer/post in Redis before counting another view. |
| **View flush interval (seconds)** | `2` | `1–60` seconds | Bulk `unnest` write-behind flush cadence from Redis to PostgreSQL. |

#### 7. `Security` — Rate Limits & Security (`/admin?tab=security`)

| Control | Default | Range / Options | Behavior |
|---|---|---|---|
| **Global Rate Limit RPS** | `100` | `1–10000` req/s | Per-IP/user 64-shard token-bucket limit; **live hot-reloaded immediately**. |
| **Login attempts per 15 min** | `15` | `1–1000` | Brute-force throttle window on login attempts. |
| **Posts / hour** | `120` | `0–100000` (`0` = unlimited) | Per-account hourly posting budget. |
| **Replies / hour** | `240` | `0–100000` (`0` = unlimited) | Per-account hourly reply budget. |
| **Follows / hour** | `150` | `0–100000` (`0` = unlimited) | Per-account hourly follow budget. |
| **Session TTL (hours)** | `720` | `1–8760` (`720` = 30 days) | Lifetime of opaque SHA-256 session tokens. |
| **Max sessions / user** | `10` | `1–100` | Caps concurrent active logins per account. |
| **New account cooldown (min)** | `0` | `0–10080` (`0` = off) | Optional waiting period before newly created accounts can post. |
| **Live IP Blocklist (IP or CIDR)** | *(empty)* | IPv4/IPv6 or CIDR list | Immediately rejects matching IPs/subnets with HTTP `403` (zero restart). |
| **Live IP Allowlist (IP or CIDR)** | *(empty)* | IPv4/IPv6 or CIDR list | **Caution:** When non-empty, *only* listed IPs/CIDRs can reach the instance (ideal for private/LAN deployments). |

#### 8. `Moderation` — Moderation Queue (`/admin?tab=moderation`)

Accessible to both **`superadmin`** and **`moderator`** accounts.

- **Status Filters:** `Open`, `Resolved`, `Dismissed`, `All` (cursor-paginated).
- **Report Cards:** Shows status badge, reason (`spam`, `harassment`, `impersonation`, `illegal`, `other`), reporter handle, timestamp, target account & clickable post excerpt, and reporter details.
- **One-Click Audited Actions** *(with optional resolution note recorded in the audit log)*:
  - **Dismiss** — Marks report dismissed without removing content or suspending the account.
  - **Delete Post** — Soft-deletes the reported post and resolves the report.
  - **Suspend User** — Suspends the reported account (revoking sessions) and resolves the report.
  - **Delete & Suspend** — Soft-deletes the post and suspends the account in one action.

#### 9. `Accounts` — Accounts & Roles (`/admin?tab=accounts`)

- **Debounced Search:** Filter accounts live by `@handle` or display name.
- **Internal Role Labels:** `superadmin` and `moderator` labels appear **exclusively inside this `/admin` view** and are never exposed on public timelines or profiles.
- **Per-Account Controls:**
  - **Role selector (`User` / `Moderator` / `Superadmin`)** — Promote or demote staff roles (locked on your own account to prevent accidental lockout).
  - **Force Logout** — Immediately revokes every active session token for that account.
  - **Suspend / Restore** — Toggles account suspension (superadmin accounts cannot be suspended without demotion first).
  - **Delete** — Permanently deletes an account with an inline **Delete? -> Confirm / Cancel** guard.

#### 10. `SMTP & Audit` — Self-Hosted SMTP & Immutable Audit Log (`/admin?tab=smtp-audit`)

- **Self-Hosted SMTP (Optional):** Connect your own local or self-hosted mail relay (zero third-party SaaS mail services required). Configure `Enable Self-Hosted SMTP`, `Use TLS / STARTTLS`, `SMTP Host`, `SMTP Port` (default `587`), `SMTP Username`, `SMTP Password` (stored secret returned masked as `********` and preserved unchanged unless you type a new password), and `From address`. Click **Test SMTP Connection** to run a live dial/TLS/auth probe with millisecond latency feedback.
- **Immutable Audit Log:** Append-only chronological record of every superadmin and moderator action with columns `Time`, `Actor`, `Action`, `Target`, `Summary`, and `IP`. Filterable by all 12 action types: `settings.update`, `invite.create`, `invite.revoke`, `user.suspend`, `user.restore`, `user.role_change`, `user.force_logout`, `user.delete`, `report.resolve`, `maintenance.flush_views`, `maintenance.rebuild_timelines`, and `maintenance.prune_sessions`.

---

## Architecture

Tersewire runs as a modular **Go 1.26** monolith (`cmd/tersewire`) with clean internal service boundaries mirroring Twitter/X's non-algorithmic core, paired with a **React 19 + TypeScript + Zustand + Vite 6 + Tailwind CSS v4** SPA (`web/`) embedded directly inside the Go binary.

```mermaid
flowchart TD
    Browser["Browser SPA (React 19 + TypeScript + Zustand + TanStack Virtual)"]
    Gateway["internal/gateway (chi API Gateway, /api/v1/*, /graphql BFF, SSE /api/v1/stream, 64-Shard Limiter, Embedded SPA)"]

    Browser -->|"REST /api/v1/* & /graphql"| Gateway
    Browser -->|"Server-Sent Events /api/v1/stream"| Gateway

    Gateway --> Gizmoduck["internal/gizmoduck (Users, Argon2id, Sessions, No-URL Bio Guard)"]
    Gateway --> Flock["internal/flock (Directed Graph: FOLLOW, BLOCK, MUTE)"]
    Gateway --> Tweetypie["internal/tweetypie (Posts, Entities, O(1) Batch Hydrator)"]
    Gateway --> Timeline["internal/timeline (Hybrid Push/Pull TLS, Strictly ID DESC)"]
    Gateway --> Engagement["internal/engagement (Likes, Reposts, Bookmarks, Lua View Buffer)"]
    Gateway --> Earlybird["internal/earlybird (tsvector GIN + pg_trgm Real-Time Search)"]
    Gateway --> Media["internal/media (EXIF Strip, Magic-Byte Check, Local Disk)"]
    Gateway --> Notifications["internal/notifications (Chronological Inbox + SSE Push)"]
    Gateway --> Instance["internal/instance & selfhost (Setup Wizard, Live Policies, Embedded PG/Cache, ACME TLS)"]

    Snowflake["internal/snowflake (64-bit Time-Ordered IDs, 0 allocs/op)"] -.->|"IDs"| Tweetypie
    Snowflake -.->|"IDs"| Gizmoduck
    Snowflake -.->|"IDs"| Notifications

    Gizmoduck --> PG[("PostgreSQL 16 (Private Embedded or External, pgxpool)")]
    Flock --> PG
    Tweetypie --> PG
    Timeline --> PG
    Engagement --> PG
    Earlybird --> PG
    Notifications --> PG
    Instance --> PG

    Gizmoduck --> Redis[("Redis 7 (In-Process Embedded or External, ZSETs & Pub/Sub)")]
    Tweetypie --> Redis
    Timeline --> Redis
    Engagement --> Redis
    Notifications --> Redis
    Instance --> Redis

    Media --> Disk[("Local Disk Storage (./data/media, Content-Keyed Immutable Files)")]
```

### Twitter/X Subsystem Mapping

| Twitter/X Subsystem | Tersewire Package | Responsibility |
|---|---|---|
| **Snowflake** | `internal/snowflake` | 64-bit time-ordered IDs (`Twepoch=1288834974657`, `41\|5\|5\|12` bits), zero-allocation, clock-rollback safe, serialized as JSON strings. |
| **Gizmoduck** | `internal/gizmoduck` | Users, Argon2id password auth, opaque SHA-256 sessions, Redis `user:{id}` cache, strict NFKC + homoglyph bio-link blocker. |
| **Tweetypie** | `internal/tweetypie` | Post CRUD (original, reply, repost, quote, soft-delete), `@mention`/`#hashtag`/URL entity extraction, O(1) batch `MGET` + `ANY($1)` hydrator. |
| **FlockDB** | `internal/flock` | Directed adjacency lists (`FOLLOW`, `BLOCK`, `MUTE`), forward/backward indexes, deadlock-free pair locking, atomic mutual unfollow on block. |
| **Timeline Service (TLS)** | `internal/timeline` | Pure reverse-chronological feeds. 16-worker async push fan-out in 500-follower Redis pipelines (`<= 800` IDs) + celebrity pull-merge (`>= fanout_celebrity_threshold`). |
| **Engagement / Counters** | `internal/engagement` | Transactional likes, reposts, bookmarks, and atomic Lua deduplicated write-behind view counter flushed to Postgres via bulk `unnest`. |
| **Earlybird** | `internal/earlybird` | Real-time full-text search (`tsvector` GIN + `pg_trgm` + hashtag/mention posting lists) supporting `from:`, `#tag`, `@mention`, `"phrase"`, and 24h raw active tags. |
| **Media Service** | `internal/media` | Multipart upload (up to 4/post, configurable formats & MB cap), magic-byte + dimension validation, JPEG/PNG EXIF stripping, immutable local disk serving. |
| **Notifications** | `internal/notifications` | Strictly chronological inbox (`REPLY`, `REPOST`, `QUOTE`, `LIKE`, `MENTION`, `FOLLOW`), block/mute suppression, live SSE delivery. |
| **Instance & Self-Host** | `internal/instance`, `internal/selfhost` | Pre-Boot Bootstrap mode, guided `/setup`, 10-section live `/admin` policies, invites, moderation queue, audit log, embedded Postgres/Redis, and automatic ACME TLS. |
| **API Gateway / BFF** | `internal/gateway` | Typed REST `/api/v1/*`, zero-dependency `/graphql` BFF, Redis Pub/Sub SSE hub (`/api/v1/stream`), 64-shard rate limiter, live IP allow/block lists, embedded/disk SPA server. |

<details>
<summary><strong>Environment Variables Reference (<code>internal/config/config.go</code>)</strong></summary>

All boot-time settings are loaded from environment variables (see [`.env.example`](.env.example)). Most operational policies can also be edited live from `/setup` or `/admin` without restarting.

| Variable | Default | Constraints / Description |
|---|---|---|
| `PORT` | `8080` | HTTP TCP listen port (`1..65535`). |
| `DATA_DIR` | `./data` | Local root for embedded PostgreSQL (`postgres/`), media (`media/`), ACME certs (`certs/`), `bootstrap.json`, and one-time `setup-token`. |
| `DATABASE_URL` | `""` *(embedded)* | Optional external PostgreSQL 16 DSN; when empty (and no external `bootstrap.json`), Tersewire runs a private isolated PostgreSQL cluster in `$DATA_DIR/postgres`. |
| `REDIS_URL` | `""` *(embedded)* | Optional external Redis 7 URL; when empty, Tersewire runs an embedded in-process Redis-compatible cache. |
| `PUBLIC_DOMAIN` | `""` | Bare domain or subdomain (e.g. `tersewire.com` or `wire.example.com`). |
| `PUBLIC_URL` | `""` | Canonical public URL (`http://` or `https://`). |
| `BASE_PATH` | `""` | Optional reverse-proxy subpath prefix (e.g. `/social`). |
| `AUTO_TLS` | `false` | Set `true` with `PUBLIC_DOMAIN` for built-in ACME HTTPS on `:443` + `:80`. |
| `TERSEWIRE_SETUP_TOKEN` | `""` *(auto-generated)* | Optional fixed one-time `/setup` token; otherwise generated and stored in `$DATA_DIR/setup-token`. |
| `POST_MAX_CHARS` | `256` | Startup default max NFC grapheme clusters per post (`1..4096`; live `/admin` range `64..512`). |
| `MAX_MEDIA_PER_POST` | `4` | Startup default max image attachments per post (`1..4`). |
| `FANOUT_CELEBRITY_THRESHOLD` | `500` | Follower count (`>= 1`) switching from push fan-out to pull-merge. |
| `MEDIA_DIR` | `$DATA_DIR/media` | Local directory for uploaded and generated media. |
| `STATIC_DIR` | `./web/dist` | Optional on-disk SPA directory (falls back to embedded SPA when built with `-tags embedweb`). |
| `COOKIE_SECURE` | `false` | Force `Secure` cookie flag (also auto-enabled over HTTPS / `X-Forwarded-Proto: https` or via `/admin`). |
| `SESSION_TTL` | `720h` | Startup session lifetime (positive Go duration; default 30 days). |
| `DATACENTER_ID` | `0` | Snowflake datacenter bits (`0..31`). |
| `WORKER_ID` | `0` | Snowflake worker bits (`0..31`). |
| `RATE_LIMIT_RPS` | `100` | Sustained per-user / per-IP token-bucket rate limit (`> 0`, hot-reloadable in `/admin`). |
| `TRUST_PROXY` | `false` | Set `true` behind Caddy/nginx/HAProxy (or toggle live in `/admin`) to honor `X-Forwarded-*` headers. |
| `ACCESS_LOG` | `false` | Emit concise HTTP request access logs to stdout. |

</details>

---

## Brand Kit

Tersewire ships a 100% local, zero-CDN brand kit inside `docs/assets/brand/` and `web/public/brand/` — featuring our **Origami Swift-on-Wire emblem** and **Pip the Wire Swift**, our friendly mascot for empty states, 404 screens, and onboarding.

<table>
  <tr>
    <td width="50%" align="center" valign="middle">
      <picture>
        <source media="(prefers-color-scheme: dark)" srcset="docs/assets/brand/logo-mark-dark.png" />
        <source media="(prefers-color-scheme: light)" srcset="docs/assets/brand/logo-mark-light.png" />
        <img src="docs/assets/brand/logo-mark-dark.png" alt="Tersewire Origami Swift-on-Wire Logo Mark" width="220" />
      </picture><br />
      <strong>Origami Swift-on-Wire Emblem</strong><br />
      <sub><code>logo-mark.svg</code> · <code>logo-mark-dark.png</code> · <code>logo-mark-light.png</code></sub>
    </td>
    <td width="50%" align="center" valign="middle">
      <picture>
        <source media="(prefers-color-scheme: dark)" srcset="docs/assets/brand/mascot-dark.png" />
        <source media="(prefers-color-scheme: light)" srcset="docs/assets/brand/mascot-light.png" />
        <img src="docs/assets/brand/mascot-dark.png" alt="Pip the Wire Swift — Tersewire Mascot" width="220" />
      </picture><br />
      <strong>Pip the Wire Swift (Mascot)</strong><br />
      <sub><code>mascot-dark.png</code> · <code>mascot-light.png</code> · <code>og-card.png</code></sub>
    </td>
  </tr>
</table>

Also included in `docs/assets/brand/` and `web/public/brand/`: adaptive `hero-dark.png` / `hero-light.png`, `1200×630` local Open Graph card (`og-card.png`), full favicon/PWA icon set (`favicon-16.png`, `favicon-32.png`, `favicon-180.png`, `icon-192.png`, `icon-512.png`, `site.webmanifest`), and 10 local SVG repo badges in `docs/assets/badges/`.

---

## Development

### Local Development Workflow (Hot Reload)

1. **Start PostgreSQL 16 and Redis 7:**

   ```bash
   docker compose up -d postgres redis
   ```

2. **Seed the chronological demo dataset** *(idempotent; promotes `@ada` to superadmin and marks setup completed)*:

   ```bash
   make seed
   # Wipe and reseed from scratch:
   go run ./cmd/seed --reset
   ```

3. **Run the Go backend + Vite HMR dev server:**

   ```bash
   # Terminal 1 — Go API server on :8080
   make dev

   # Terminal 2 — React + Vite HMR dev server
   cd web && pnpm install && pnpm run dev
   ```

### Tests, Benchmarks & Builds

```bash
# Full Go unit + live integration test suite with race detector
make test
# Equivalent: go test -race -count=1 ./...

# Benchmark 64-bit Snowflake ID generator (0 B/op, 0 allocs/op)
make bench
# Equivalent: go test -race -bench=. -benchmem ./internal/snowflake/...

# Go static analysis + TypeScript typecheck
make lint

# Full frontend verification (typecheck, ESLint, production Vite build)
cd web && pnpm run typecheck && pnpm run lint && pnpm run build

# Build the single self-contained binary with embedded React SPA
make build
```

### Documentation, Contributing & License

- **[Architecture Deep Dive](docs/ARCHITECTURE.md)** — Subsystem mapping, concurrency & scaling design, security defense-in-depth
- **[API Contract](docs/API_CONTRACT.md)** — REST `/api/v1/*`, GraphQL `/graphql`, SSE `/api/v1/stream`, error codes
- **[Contributing Guide](CONTRIBUTING.md)** — Development workflow and non-negotiable PR guardrails
- Licensed under the **[MIT License](LICENSE)**.
