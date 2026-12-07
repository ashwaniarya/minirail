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
- **Docker**: Builds images from Dockerfiles, runs containers with published ports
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
- **Domains**: Automatic subdomain routing via Caddy (app-name.yourdomain.com)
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
# Default credentials: admin / admin (local dev only)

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

Tested on Ubuntu 22.04 LTS (generic Linux, any VPS provider).

### Prerequisites

- VPS with public IP (1 GB RAM minimum, 2 GB recommended)
- Domain name with wildcard DNS: `*.yourdomain.com` and `yourdomain.com` both pointing to your VPS IP
- Ports 80 and 443 open to the internet

### Bootstrap

```bash
# On your VPS
curl -fsSL https://raw.githubusercontent.com/ashwaniarya/minirail/main/bootstrap/vps-setup.sh | sudo bash -s -- yourdomain.com admin@example.com

# Wait for setup (5-10 minutes)
# Script installs: Docker, Caddy, Postgres, builds minirail, configures systemd

# Check status
sudo systemctl status minirail
sudo systemctl status caddy

# View logs
sudo journalctl -u minirail -f
```

The bootstrap script:
- Installs Docker Engine
- Creates `minirail` user and directories
- Builds minirail from source
- Sets up Postgres and Caddy containers
- Creates systemd service
- **Generates random admin password** (saved to `/opt/minirail/.env`)

**Get admin password:**
```bash
sudo cat /opt/minirail/.env | grep ADMIN_PASSWORD
```

**Dashboard:** `https://console.yourdomain.com`

### DNS Setup

Before running bootstrap, configure DNS with your domain registrar:

| Type | Name | Value | TTL |
|------|------|-------|-----|
| A | @ | `your.vps.ip` | 300 |
| A | * | `your.vps.ip` | 300 |

Wait for DNS propagation (check with `dig yourdomain.com` and `dig random.yourdomain.com`).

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
4. Format: `postgres://user:pass@postgres:5432/dbname`

Your app connects to Postgres on hostname `postgres` (Docker network).

### GitHub Webhook (Auto-deploy on push)

In your GitHub repo:
1. Go to Settings > Webhooks > Add webhook
2. **Payload URL**: `https://console.yourdomain.com/webhook`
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
- **Resource limits**: Basic limits set (512M memory, 0.1 CPU per container) but can be adjusted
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
export ADMIN_PASSWORD="admin"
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
