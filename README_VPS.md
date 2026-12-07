# minirail (VPS Edition)

A lightweight Railway-style hosting platform that runs on a single VPS. Push to GitHub, and minirail builds and deploys your app with automatic HTTPS.

**🎯 Supported Platforms:**
- **Oracle Cloud Always Free** ⭐ (4 OCPU ARM64 / 24 GB / 200 GB) - **$0/month** forever - [Setup Guide](README_ORACLE.md)
- **OVHcloud VPS-2** (4 vCore x86_64 / 8 GB / 75 GB) - ~$11/month
- **Any Ubuntu 22.04+ VPS** with Docker support

**🐧 OS:** Ubuntu 22.04+  
**📦 Stack:** Docker Engine + Caddy + PostgreSQL  
**🏗️ Architectures:** x86_64 (amd64) and ARM64 (aarch64)  

## Architecture

```mermaid
graph TB
    GitHub[GitHub Push] -->|webhook| ControlPlane[minirail Control Plane<br/>Go HTTP Server]
    
    ControlPlane -->|docker build| Builder[Docker Build]
    Builder -->|push| Registry[Container Registry<br/>localhost:5000 or external]
    
    Registry -->|pull image| Docker[Docker Engine<br/>Container Manager]
    
    ControlPlane -->|create/update| Docker
    ControlPlane -->|add route| Caddy[Caddy Reverse Proxy<br/>Auto HTTPS]
    
    Docker -->|Container1<br/>web/worker/cron| App1[App Container]
    Docker -->|Container2| App2[App Container]
    Docker -->|ContainerN| AppN[App Container]
    
    Internet[Internet :80/:443] -->|HTTPS| Caddy
    Caddy -->|proxy| App1
    Caddy -->|proxy| App2
    
    App1 -.->|DATABASE_URL| Postgres[(PostgreSQL<br/>Container)]
    App2 -.->|DATABASE_URL| Postgres
    
    ControlPlane -->|state| FileStore[File Storage<br/>JSON files]
```

## What it does

- **App types:** web (public HTTPS URL), worker (background job), cron (scheduled task)
- **Builds:** Dockerfile-based builds using Docker Engine. Railpack auto-detect coming soon.
- **Deploys:** GitHub push webhook (HMAC-verified) or the Deploy button
- **Databases:** PostgreSQL container, one database per app
- **Dashboard:** create apps, set env vars, deploy, attach Postgres, stream logs
- **State:** File-based JSON storage (no extra database needed)
- **Routing:** Caddy reverse proxy with automatic HTTPS via Let's Encrypt

## Quick Start

### 1. Bootstrap a fresh Ubuntu VPS

```bash
# As root
bash <(curl -fsSL https://raw.githubusercontent.com/owner/minirail/main/bootstrap/vps-setup.sh)
```

This installs:
- Docker Engine
- Caddy
- PostgreSQL container
- UFW firewall (ports 22, 80, 443)
- fail2ban
- Creates `minirail` user

### 2. Build and deploy minirail

```bash
# On your dev machine
git clone https://github.com/owner/minirail
cd minirail
GOOS=linux GOARCH=amd64 go build -o minirail ./cmd/minirail-docker

# Copy to VPS
scp minirail root@your-vps:/opt/minirail/bin/

# Create environment file
cat > /tmp/minirail.env <<EOF
DOMAIN=apps.example.com
ADMIN_PASSWORD=$(openssl rand -base64 32)
WEBHOOK_SECRET=$(openssl rand -base64 32)
GITHUB_TOKEN=ghp_your_token_here
PG_ADMIN_URL=postgresql://postgres:PASSWORD@localhost:5432/postgres
REGISTRY=localhost:5000
DATA_DIR=/opt/minirail/data
CADDY_ADMIN_URL=http://localhost:2019
ADDR=:8080
SCHEME=https
EOF

scp /tmp/minirail.env root@your-vps:/opt/minirail/.env
rm /tmp/minirail.env

# Install systemd service
scp bootstrap/minirail.service root@your-vps:/etc/systemd/system/
ssh root@your-vps "systemctl daemon-reload && systemctl enable --now minirail"
```

### 3. Configure DNS

Point these A records to your VPS IP:
- `apps.example.com`
- `*.apps.example.com`
- `console.apps.example.com`

Caddy will automatically obtain HTTPS certificates.

### 4. Access dashboard

Open `https://console.apps.example.com`  
Username: `admin`  
Password: (from `/opt/minirail/.env`)

## Deploy an app

1. Click "New App" in the dashboard
2. Enter:
   - Name: `hello`
   - Repo: `https://github.com/owner/repo`
   - Branch: `main`
   - Type: `web`
3. Click "Deploy"
4. Wait for build to complete
5. Access at `https://hello.apps.example.com`

## Backup & Restore

### Automated nightly backups

```bash
# Install backup cron job
sudo crontab -e -u minirail

# Add:
0 2 * * * /opt/minirail/bin/backup.sh
```

Backups are saved to `/opt/minirail/backups/` with 7-day retention.

**Optional:** Sync to S3
```bash
# In /opt/minirail/.env, add:
REMOTE_BACKUP_ENABLED=true
S3_BUCKET=my-minirail-backups
AWS_ACCESS_KEY_ID=...
AWS_SECRET_ACCESS_KEY=...
```

### Manual backup

```bash
sudo -u minirail /opt/minirail/bin/backup.sh
```

### Restore from backup

```bash
# Stop minirail
sudo systemctl stop minirail

# Restore PostgreSQL
gunzip < /opt/minirail/backups/postgres-20261207-020000.sql.gz | \
  docker exec -i minirail-postgres psql -U postgres

# Restore app data
tar xzf /opt/minirail/backups/app-data-20261207-020000.tar.gz -C /opt/minirail

# Start minirail
sudo systemctl start minirail
```

## Monitoring

```bash
# Service status
sudo systemctl status minirail

# Logs
sudo journalctl -u minirail -f

# Docker containers
docker ps

# Caddy routes
curl http://localhost:2019/config/apps/http/servers/minirail/routes

# Resource usage
htop
docker stats
```

## Configuration

Environment variables in `/opt/minirail/.env`:

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `DOMAIN` | Yes | - | Base domain (e.g. `apps.example.com`) |
| `ADMIN_PASSWORD` | Yes | - | Dashboard password |
| `WEBHOOK_SECRET` | Yes | - | GitHub webhook secret |
| `GITHUB_TOKEN` | No | - | For private repos (fine-grained, read-only Contents) |
| `PG_ADMIN_URL` | No | - | PostgreSQL admin connection string |
| `REGISTRY` | No | `localhost:5000` | Container registry |
| `DATA_DIR` | No | `/opt/minirail/data` | App state directory |
| `CADDY_ADMIN_URL` | No | `http://localhost:2019` | Caddy admin API |
| `ADDR` | No | `:8080` | Listen address |
| `SCHEME` | No | `https` | URL scheme for apps |

## Differences from K8s version

### Removed
- ❌ Kubernetes (DOKS)
- ❌ Traefik Ingress
- ❌ Terraform infrastructure
- ❌ DigitalOcean managed services
- ❌ BuildKit Jobs
- ❌ Helm charts
- ❌ Valkey/Redis (can be added back as container)

### Added
- ✅ Docker Engine API for container management
- ✅ Caddy for reverse proxy + auto HTTPS
- ✅ File-based state (JSON)
- ✅ VPS bootstrap script
- ✅ Automated backup to local disk / S3
- ✅ systemd service
- ✅ Single-binary deployment

### Kept
- ✅ Web / worker / cron app types
- ✅ GitHub webhook integration
- ✅ Dockerfile builds
- ✅ Per-app PostgreSQL databases
- ✅ Environment variables
- ✅ Dashboard UI
- ✅ Log streaming

## Estimated Cost

**OVHcloud VPS-2 (Mumbai):** ~₹1,200/month (~$14/month)
- 4 vCore
- 8 GB RAM
- 75 GB SSD
- 500 Mbps bandwidth

**Compare to K8s version:** ~$80/month on DigitalOcean

## Limitations

- Single-node: no horizontal scaling or high availability
- Build queue: one build at a time (builds run sequentially)
- Resource limits: 0.1 CPU / 512 MB per container (adjustable)
- No automatic node upgrades (manual `apt upgrade`)
- No managed backups (self-hosted backup script)

## Development

```bash
# Run tests
go test ./internal/...

# Build
go build -o minirail ./cmd/minirail-docker

# Local development
# (Use Docker Desktop or Podman)
export DOMAIN=localhost
export ADMIN_PASSWORD=dev
export WEBHOOK_SECRET=dev
export REGISTRY=localhost:5000
export DATA_DIR=./data
./minirail
```

## Troubleshooting

### App not accessible
- Check DNS: `dig +short app.apps.example.com`
- Check Caddy routes: `curl http://localhost:2019/config/`
- Check container: `docker ps | grep minirail-app`

### Build failed
- Check logs: `docker logs minirail`
- Verify GitHub token: `git ls-remote https://github.com/owner/repo`
- Check Dockerfile exists in repo

### Out of disk space
- Clean old images: `docker system prune -a`
- Check backups: `du -sh /opt/minirail/backups`

## Security

- Dashboard over HTTPS with basic auth
- GitHub webhooks HMAC-verified
- Firewall: only 22, 80, 443 open
- fail2ban protects SSH
- Containers run as non-root where possible
- PostgreSQL only accessible from localhost

## License

[MIT](LICENSE)

---

**Migration guide:** See [`docs/architecture/MIGRATION.md`](docs/architecture/MIGRATION.md) for migrating from the K8s version.
