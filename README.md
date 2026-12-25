# minirail

A tiny self-hosted Railway-style platform: push to GitHub, it builds and runs your app in Docker, Caddy gives it a domain with HTTPS.

## Architecture

```mermaid
graph TB
    GitHub[GitHub Push] -->|webhook| Console[minirail Console<br/>:8080]
    Console -->|docker build & run| Docker[Docker Engine]
    
    subgraph VPS
        Docker --> Caddy[Caddy Container<br/>:80/:443<br/>reverse proxy]
        Docker --> Postgres[Postgres Container<br/>:5432]
        Docker --> App1[App Container 1<br/>your-app:8080]
        Docker --> App2[App Container 2<br/>...]
        Docker --> AppN[App Container N<br/>...]
        
        Caddy -->|proxy| App1
        Caddy -->|proxy| App2
        Caddy -->|proxy| AppN
        Caddy -->|proxy| Console
        
        App1 -.->|DATABASE_URL| Postgres
        App2 -.->|DATABASE_URL| Postgres
    end
    
    Internet[Internet] -->|HTTPS| Caddy
    Browser[Browser] -->|console.yourdomain.com| Caddy
    Browser -->|app1.yourdomain.com| Caddy
```

**How it works:**
- **Console**: Go web app that manages apps, triggers builds, runs containers
- **Docker**: Builds images from Dockerfiles and runs them on the minirail network
- **Caddy**: Reverse proxy with automatic HTTPS (Let's Encrypt)
- **Apps**: Your containers, each gets a subdomain and optional Postgres database
- **State**: JSON files in `data/` directory (no external database)

## Features

What actually works and is tested:

- **App types**: web (public HTTPS URL), worker (background process), cron (scheduled task with run-now button)
- **Builds**: Docker build from your Dockerfile (Railpack auto-detect not yet implemented)
- **Deploy**: GitHub push webhook (HMAC-verified) or manual Deploy button
- **Databases**: Postgres container, one database per app, `DATABASE_URL` injected
- **Dashboard**: Create apps, set env vars, deploy, run cron jobs, view logs, delete apps
- **Auth**: Basic HTTP auth with admin password
- **Domains**: Automatic subdomain routing via Caddy (app-name.yourdomain.com); optional extra hostnames per web app (for example angel.example.com)
- **Resources**: per-app memory limit (default 512m, max 8g) and persistent named volumes (`name:/path`, Docker volume `minirail-<app>-<name>`, kept on redeploy and delete). An app made from an image gets one for every volume the image declares: you can rename it, but not remove it
- **HTTPS**: Automatic certificates via Caddy (Let's Encrypt)
- **Networking**: Apps use Docker bridge network with stable container names, Caddy routes updated automatically

## Quick Start Locally

Requires Docker Desktop (Mac/Windows) or Docker Engine (Linux).

```bash
# Clone the repo
git clone https://github.com/ashwaniarya/minirail
cd minirail

# Start everything (Postgres, Caddy, minirail console)
./run-local.sh

# Open dashboard
# http://console.localhost
# Username: admin. The password is ADMIN_PASSWORD in .env.local (generated on first run)

# Deploy sample app
# In dashboard: click "New App"
# - Name: hello
# - Repo: https://github.com/ashwaniarya/minirail
# - Branch: main
# - Root: examples/hello-node
# - Type: web
# - Port: 8080
# Click "Create" then "Deploy"

# Access your app
# http://hello.localhost
```

The script creates `.env.local` and starts Postgres, Caddy, and the minirail console. Apps are served at `*.localhost` (Chrome, Firefox, and curl).

`MINIRAIL_PORT` is the console port. The script writes it to `.env.local` (`ADDR`), gives it to Caddy as the `console.localhost` upstream, and `scripts/e2e.sh` reads the same value. You do not set `ADDR` or `MINIRAIL_URL` yourself.

Before it starts anything, the script checks that these host ports are free. If one is taken, it stops and names the variable to change. A non-root permission error on port 80 is not "in use": on a Mac that bind fails even when nothing is listening, and Docker Desktop can still publish 80. A real listener, such as Cursor on `127.0.0.1:8080`, still stops the script.

| Port | Variable | Default |
|------|----------|---------|
| minirail console | `MINIRAIL_PORT` | 8080 |
| Postgres | `POSTGRES_PORT` | 54320 |
| Caddy HTTP | `CADDY_HTTP_PORT` | 80 |
| Caddy admin | `CADDY_ADMIN_PORT` | 2019 |

Cursor on a Mac often already listens on `127.0.0.1:8080` and `127.0.0.1:54320`. Move both:

```bash
MINIRAIL_PORT=8099 POSTGRES_PORT=54329 ./run-local.sh
```

Then, in another terminal, `bash scripts/e2e.sh`. It uses the ports just written to `.env.local`.

**Stop:**
```bash
docker compose -f docker-compose.local.yml down
```

## Deploy on a VPS

The intended host is an Oracle Cloud Always Free Ampere A1 (ARM64, Ubuntu) in your home region. A Hetzner ARM64 Ubuntu VM is the fallback. The same script runs on either. It does not deploy anything by itself until you run it on the VM.

### Prerequisites

- Ubuntu 22.04 or 24.04, x86_64 or ARM64, with a public IPv4
- 4 GB RAM is a practical floor once Postgres and a Docker build are both running
- DNS: `yourdomain.com` and `*.yourdomain.com` point at the VM (DNS only, no proxy)
- Cloud firewall allows TCP 22, TCP 80, TCP 443, and UDP 443

On Oracle, also add those ports to the VCN security list. Do not enable ufw there. Oracle warns that ufw can stop an Ubuntu VM from booting. The script's default is iptables.

### Bootstrap

Clone the repo on the VM, then run the script from that checkout. It reads the domain and the certificate email. It does not ignore them, and it does not use a placeholder email.

```bash
git clone https://github.com/ashwaniarya/minirail
cd minirail
sudo ./bootstrap/vps-setup.sh yourdomain.com you@example.com
```

What that run does, in order:

1. Installs Docker Engine
2. Creates the `minirail` user in the `docker` group (the group exists only after Docker is installed)
3. Opens 22, 80, and 443 with iptables. `minirail-firewall.service` re-applies the rules at boot and before each Docker start, after `netfilter-persistent.service` when that unit exists
4. Installs Go and builds `/opt/minirail/bin/minirail`
5. Starts Caddy and Postgres with `bootstrap/platform.compose.yml`
6. Writes `/opt/minirail/.env` and installs the systemd unit

Caddy is a container on the `minirail` network, so it can dial `minirail-<app>-web:<port>`. Postgres is on that same network under the name `postgres`. The console on the host uses `127.0.0.1` and the published Postgres port. An app's `DATABASE_URL` uses `postgres:5432` when the admin URL is a loopback address.

The Caddy admin API listens on `172.30.255.2:2019` on a private network. App containers are not attached to it. minirail uses `CADDY_ADMIN_URL=http://172.30.255.2:2019`.

A second run is safe. It keeps the passwords already on disk and does not print them. Read them on the VM:

```bash
sudo grep '^ADMIN_PASSWORD=' /opt/minirail/.env
```

**Dashboard:** `https://console.yourdomain.com`

**Firewall choices:**

| MINIRAIL_FIREWALL | What happens |
|---|---|
| `iptables` (default) | Host rules for 22, 80, 443. Use this on Oracle. |
| `none` | The script applies only the DOCKER-USER rules: app containers cannot reach cloud metadata (169.254.0.0/16, DNS to 169.254.169.254 still works). It adds or changes no host INPUT rule, so the console port (default 8080, plain HTTP on all interfaces) stays open to app containers and to the network. Block that port for every source except loopback and the Caddy container address in your own host firewall. A cloud firewall alone is not enough, because it never sees container traffic. Allow only 22, 80, and 443 there so the admin password does not travel in clear. |
| `ufw` | Runs ufw. Do not use this on Oracle Ubuntu images. |

```bash
sudo MINIRAIL_FIREWALL=none ./bootstrap/vps-setup.sh yourdomain.com you@example.com
```

**Check:**

```bash
sudo systemctl status minirail
sudo docker compose --env-file /opt/minirail/.env -f /opt/minirail/platform/platform.compose.yml ps
sudo journalctl -u minirail -f
```

There is no host `caddy` service. Restarting the Caddy container keeps app routes (`caddy run --resume`). Starting minirail also re-pushes routes from its saved apps.

To prove the same topology without a public DNS name, point compose at `bootstrap/Caddyfile.http` (`auto_https off`) and run `bash scripts/vps-e2e.sh`.

### DNS Setup

Before the certificates succeed, both names must reach the VM:

| Type | Name | Value | Proxy |
|------|------|-------|-------|
| A | yourdomain.com | VM public IP | off |
| A | *.yourdomain.com | VM public IP | off |

`dig console.yourdomain.com` should show the VM address. A proxied record hides the VM from Let's Encrypt.

## Deploying an App

### Requirements

Your app repo must have:
- **Dockerfile** at root or in subdirectory (Railpack auto-detect not yet implemented)
- Expose a port (for web apps)
- Respond to HTTP requests on that port

### Via Dashboard

1. Open `https://console.yourdomain.com`
2. Login with admin credentials
3. Click "New App"
4. Fill form:
   - **Name**: URL-safe name (becomes `name.yourdomain.com`)
   - **Repo**: `https://github.com/owner/repo`
   - **Branch**: `main` (or any branch)
   - **Root**: path to directory with Dockerfile (`.` for repo root)
   - **Type**: `web`
   - **Port**: port your app listens on (e.g. `8080`, `3000`)
   - **Image**: a ready-made image such as `postgres:17`, instead of Repo and Branch. Each deploy pulls it again
   - **Project** (optional): apps with the same project reach each other on a private network
5. Click "Create"
6. Click "Deploy" to build and start

**Build time:** 1-5 minutes depending on dependencies.

### Environment Variables

In app detail page:
1. Click "Environment Variables" section
2. Add key-value pairs (e.g. `API_KEY=secret123`)
3. Click "Update"
4. Redeploy for changes to take effect

### Postgres Database

In app detail page:
1. Click "Attach Postgres"
2. Database and user created automatically
3. `DATABASE_URL` injected into app environment
4. Format: `postgresql://user:pass@postgres:5432/dbname`

The app connects on the Docker network. The hostname is `postgres` and the port is `5432`, including when the host itself uses `127.0.0.1` and a different published port. Attaching Postgres restarts a deployed container so the new URL is in its environment. A non-loopback admin URL (an external database) is left as-is.

### Database Backup and Restore

`backup.sh` dumps `minirail-postgres` and every app whose image is a Postgres image (its environment sets `PGDATA`). The files are `postgres-<timestamp>.sql.gz` and `<app>-<type>-<timestamp>.sql.gz`. The platform's own archives are saved before any app's dump starts. If a database cannot be dumped, a stopped one included, the others are still saved, the script exits with an error, and the old dumps of that database are kept.

Each dump may take 30 minutes (`BACKUP_DUMP_TIMEOUT`), and an app's dump may be 2048 MB compressed (`BACKUP_APP_DUMP_MAX_MB`). Change them in `/etc/minirail/backup.env`. The nightly service stops after 8 hours in total.

`BACKUP_SYNC_COMMAND` copies the archives off the box and needs `BACKUP_AGE_RECIPIENT`. It runs twice a night: after the platform's own archives are saved, and at the end with the app dumps. Each run may take 1 hour (`BACKUP_SYNC_TIMEOUT`). Archives from before `BACKUP_AGE_RECIPIENT` was set are encrypted first.

To restore, stop the apps that use the database, then on the VPS:

```bash
/opt/minirail/bin/restore.sh <container> <dump.sql.gz>

# Encrypted dump
BACKUP_AGE_IDENTITY=/path/to/age-key.txt /opt/minirail/bin/restore.sh <container> <dump.sql.gz.age>
```

It works only into an empty server: one that already has tables is refused. If a restore stops halfway, start again with an empty database volume. Roles and passwords become the ones in the dump.

### GitHub Webhook (Auto-deploy on push)

In your GitHub repo:
1. Go to Settings > Webhooks > Add webhook
2. **Payload URL**: `https://console.yourdomain.com/webhook/github`
3. **Content type**: `application/json`
4. **Secret**: Get from `.env` file on VPS: `WEBHOOK_SECRET` value
5. **Events**: Just the push event
6. Click "Add webhook"

Now every push to the configured branch triggers a build and deploy.

### Cron Jobs

Create a cron-type app and click "Run now" button in the dashboard to execute it on demand. Scheduled execution (recurring cron) requires schedule configuration.

## Testing

Run the full test suite:

```bash
# Unit tests
go test ./...

# End-to-end test (requires running minirail instance)
./scripts/e2e.sh
```

Tests cover:
- App configuration and storage
- Docker client operations
- Caddy routing client
- Web template rendering
- Complete deploy flow

## Known Limitations

Honest list of what is not yet implemented or has constraints:

**Not Implemented:**
- **Railpack auto-detect**: Must provide Dockerfile (no automatic language detection)
- **Scheduled cron**: Manual run-now works, but recurring schedules not yet implemented
- **Valkey/Redis**: Dropped from initial version (Postgres only)
- **Build caching**: Each build is from scratch (no layer caching between deploys)
- **Log streaming**: View logs only via `docker logs` on server (no live dashboard streaming)
- **Metrics and monitoring**: No built-in metrics (use external APM)
- **Multi-region**: Single VPS only (no distributed setup)
- **High availability**: No redundancy (single point of failure)
- **Rolling deploys**: Stop old container, start new one (brief downtime)

**Current Design Constraints:**
- **Single host**: All containers run on one VPS (vertical scaling only)
- **Docker networking**: Containers use minirail bridge network with stable names, Caddy routes to container:port automatically. For VMs with broken bridge networking, set `USE_PUBLISHED_PORTS=true` to fall back to published ports via host.docker.internal
- **Resource limits**: Memory defaults to 512m and is `APP_MEMORY_LIMIT` (Docker `--memory`, for example `1g`, minimum `64m`). CPU defaults to 1 and is `APP_CPU_LIMIT` (Docker `--cpus`, for example `0.5` or `2`)
- **HSTS**: minirail sends `Strict-Transport-Security: max-age=31536000` (no `includeSubDomains`) on app routes and the console. `APP_HSTS` is `on` (default) or `off`; anything else fails startup
- **No secrets management**: Environment variables stored in plain JSON files
- **Basic auth only**: One admin password for entire dashboard (no user accounts)

**Production Readiness:**
- Suitable for personal projects, staging environments, and small internal tools
- Not recommended for high-traffic production without additional hardening
- Consider adding: TLS for Postgres, encrypted storage, backup automation, monitoring

## Development

```bash
# Run tests
go test ./...

# Build binary
go build -o minirail ./cmd/minirail

# Run locally (requires Postgres and Caddy)
export POSTGRES_URL="postgres://user:pass@localhost:5432/minirail"
export CADDY_ADMIN_URL="http://localhost:2019"
export ADMIN_PASSWORD="<ADMIN_PASSWORD from .env.local>"
export DATA_DIR="./data-dev"
export BUILD_DIR="./builds-dev"
./minirail
```

## Contributing

This is a learning project and personal tool. Feel free to fork and adapt to your needs.

## License

[MIT](LICENSE)

---

**Why minirail?**

Railway is excellent for production, but for hobby projects and learning, running your own deployment platform on a VPS gives you full control and understanding of the stack. Perfect for personal projects, demos, staging environments, and learning Docker deployment patterns.

**Tech Stack:**
- Go 1.26 (web server + Docker client)
- Docker (build + runtime)
- Caddy 2 (reverse proxy + HTTPS)
- Postgres 17 (databases)
- HTML templates (dashboard UI)

**Architecture Decisions:**
- File-based state (not SQL) keeps it simple and portable
- Docker CLI (not API) makes it easy to debug and understand
- Caddy (not nginx) for automatic HTTPS with zero config
- Single binary (not microservices) for easy deployment
- No Kubernetes (too complex for single-host use case)
