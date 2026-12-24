# Migration Guide: Kubernetes → VPS/Docker

**Created:** 2026-12-07  
**Status:** Ready for review

## Overview

This guide covers migrating from the Kubernetes-based minirail (DigitalOcean DOKS + Traefik) to the VPS-based version (Docker + Caddy).

## Why migrate?

| Aspect | K8s Version | VPS Version |
|--------|-------------|-------------|
| **Cost** | ~$80/month | ~$14/month |
| **Complexity** | Kubernetes, Helm, Terraform | Docker, systemd |
| **Setup time** | 30+ minutes | 10 minutes |
| **Resource efficiency** | Cluster overhead | Direct container execution |
| **Maintenance** | K8s upgrades, node pools | `apt upgrade` + Docker |

## Architecture Changes

### Before (K8s/DO)
```
GitHub → Webhook → Control Plane (in K8s pod)
                       ↓
                BuildKit Jobs (K8s)
                       ↓
                  DOCR registry
                       ↓
                K8s Deployments/CronJobs
                       ↓
        DO Load Balancer + Traefik Ingress
                       ↓
                 Apps (pods)
                       ↓
        DO Managed Postgres + Valkey
```

### After (VPS/Docker)
```
GitHub → Webhook → Control Plane (native binary)
                       ↓
                Docker build (CLI)
                       ↓
            localhost:5000 or external registry
                       ↓
                Docker containers
                       ↓
                Caddy (auto HTTPS)
                       ↓
            Apps (containers)
                       ↓
        PostgreSQL container
```

## Component Mapping

| K8s Component | VPS Equivalent | Notes |
|---------------|----------------|-------|
| `kubectl` / K8s API | Docker Engine API | Container CRUD via Docker SDK |
| ConfigMap (app state) | JSON file | `/opt/minirail/data/apps.json` |
| Secret (env vars) | JSON file | `/opt/minirail/data/env/<app>.json` |
| Secret (registry) | Env vars | `REGISTRY_USER`, `REGISTRY_PASS` |
| Deployment | Docker container | `minirail-<app>-<type>` |
| Service | Caddy route | Reverse proxy config |
| Ingress | Caddy route | Auto HTTPS + proxy |
| Job (build) | Docker build | `docker build` via SDK |
| DO Managed Postgres | Postgres container | `minirail-postgres` |
| Valkey | (removed) | Can add as container if needed |
| Helm | systemd | Service management |
| Terraform | Bash script | `bootstrap/vps-setup.sh` |

## Code Changes

### Removed Packages
- `internal/apps/manifests.go` - K8s manifest builders
- `internal/apps/apply.go` - K8s apply logic
- `internal/apps/store.go` - K8s ConfigMap/Secret operations
- `internal/build/job.go` - BuildKit Job spec
- `internal/build/reconcile.go` - K8s Job reconciliation

### New Packages
- `internal/docker/` - Docker Engine API client
- `internal/caddy/` - Caddy admin API client
- `internal/storage/` - File-based app state
- `internal/build/docker_build.go` - Docker-based builds

### Modified Packages
- `internal/apps/config_docker.go` - New config (no K8s vars)
- `internal/web/server_docker.go` - Docker+Caddy integration
- `cmd/minirail-docker/main.go` - New entry point

### Retired (not removed)
Old K8s code remains in the repo for reference but is not built:
- `cmd/minirail/main.go` - Original K8s-based entry point
- `infra/` - Terraform for DigitalOcean
- All K8s-dependent `internal/` files

## Migration Steps

### 1. Export app data from K8s cluster

```bash
umask 077   # exports below hold secrets

# List all apps
kubectl get configmaps -n apps -l paas/app

# Export each app's config
kubectl get configmap <app>-app -n apps -o json > app-config.json
kubectl get secret <app>-env -n apps -o json > app-env.json

# Export database credentials
kubectl get secret <app>-db -n apps -o json > app-db.json

# After step 5: shred -u app-config.json app-env.json app-db.json minirail-dbs.sql.gz
```

### 2. Dump PostgreSQL data

```bash
umask 077

# Get DO Managed Postgres credentials
terraform output -raw pg_admin_uri

# Dump all app databases
pg_dumpall -h <host> -U doadmin | gzip > minirail-dbs.sql.gz   # current directory, not /tmp
```

### 3. Provision VPS

```bash
# Bootstrap Ubuntu VPS
ssh your-user@your-vps   # non-root user with sudo
git clone https://github.com/owner/minirail.git /opt/minirail-src
cd /opt/minirail-src
git log -1 --format='%H %an %s'   # check this is the commit you expect
less bootstrap/vps-setup.sh       # read before running with sudo
sudo ./bootstrap/vps-setup.sh <domain> <acme-email>
```

### 4. Restore PostgreSQL data

```bash
# Copy dump to VPS
scp minirail-dbs.sql.gz your-user@your-vps:~/

# Restore
ssh your-user@your-vps
umask 077
gunzip < ~/minirail-dbs.sql.gz | sudo docker exec -i minirail-postgres psql -U postgres
shred -u ~/minirail-dbs.sql.gz || rm ~/minirail-dbs.sql.gz
```

### 5. Migrate app configs

For each app:

```bash
# Extract from K8s ConfigMap JSON
APP_NAME=$(jq -r '.metadata.labels["paas/app"]' app-config.json)
REPO=$(jq -r '.data.repo' app-config.json)
BRANCH=$(jq -r '.data.branch' app-config.json)
TYPE=$(jq -r '.data.type' app-config.json)

# Create app in VPS via dashboard or API
# Credentials go through a curl config, never argv. Set ADMIN_PASSWORD with a hidden prompt first.
printf 'user = "admin:%s"\n' "$ADMIN_PASSWORD" | \
  curl --config - https://console.apps.example.com/apps/new \
  -d "name=$APP_NAME&repo=$REPO&branch=$BRANCH&type=$TYPE"

# Set env vars
kubectl get secret <app>-env -n apps -o json | \
  jq -r '.data | to_entries[] | "\(.key)=\(.value | @base64d)"' | \
  curl --config <(printf 'user = "admin:%s"\n' "$ADMIN_PASSWORD") \
    https://console.apps.example.com/apps/$APP_NAME/env --data-urlencode env@-
```

### 6. Update DNS

Change DNS from DO Load Balancer IP to VPS IP:
```
*.apps.example.com   A   <VPS-IP>
console.apps.example.com A <VPS-IP>
```

### 7. Update GitHub webhooks

Change webhook URL from K8s LB to VPS:
```
https://console.apps.example.com/webhook/github
```

### 8. Redeploy apps

For each app, trigger a deploy in the dashboard. This will:
1. Build the image
2. Create the container
3. Add Caddy route
4. Serve traffic

### 9. Verify

- Check apps are accessible: `https://<app>.apps.example.com`
- Check database connections work
- Check GitHub webhooks trigger builds
- Monitor logs: `journalctl -u minirail -f`

### 10. Tear down K8s cluster

Once verified:
```bash
make down   # from the repo root
```

## Rollback Plan

If migration fails:

1. Keep K8s cluster running during migration
2. Update DNS back to DO Load Balancer IP
3. Investigate VPS issue
4. Fix and retry

## Post-Migration

### Monitor for 7 days
- App uptime
- Build success rate
- Resource usage (`htop`, `docker stats`)
- Disk usage (`df -h`)

### Set up monitoring
- External uptime monitor (e.g. UptimeRobot)
- Disk space alerts
- Backup verification

### Optimize
- Tune container resource limits in `internal/docker/client.go`
- Adjust backup retention in `bootstrap/backup.sh`
- Review firewall rules

## Breaking Changes

### Removed features (v1)
- **Valkey/Redis:** Not included. Add as container if needed.
- **Horizontal scaling:** Single node only. Replicas=1 always.
- **CronJob "run now":** Not yet implemented in VPS version.
- **Railpack auto-detect:** Only Dockerfile supported initially.

### Configuration changes
- Env var names changed (see `README_VPS.md`)
- State directory is `/opt/minirail/data` instead of K8s objects
- Registry defaults to `localhost:5000` instead of DOCR

### API changes
- Dashboard URLs are the same
- Webhook endpoint is the same
- GitHub token still uses fine-grained PAT

## FAQ

**Q: Can I keep using DOCR?**  
A: Yes, set `REGISTRY=registry.digitalocean.com/<name>` and provide credentials.

**Q: What about multi-region?**  
A: Not supported in VPS version. This is a single-node deployment.

**Q: Can I scale horizontally?**  
A: No. For horizontal scaling, stay on K8s or consider managed PaaS.

**Q: What if my VPS goes down?**  
A: Restore from nightly backup on a new VPS (`bootstrap/restore.sh` loads the databases). Automate with infrastructure-as-code if needed.

**Q: Can I use external Postgres?**  
A: Yes, set `PG_ADMIN_URL` to external Postgres connection string.

**Q: Does this support private GitHub repos?**  
A: Yes, provide `GITHUB_TOKEN` (fine-grained PAT with Contents read).

## Support

- **Issues:** GitHub Issues
- **Docs:** `README_VPS.md`
- **Logs:** `journalctl -u minirail -f`
- **Community:** (add link if applicable)
