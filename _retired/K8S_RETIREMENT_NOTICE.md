# Kubernetes Version Retired

**Date:** 2026-12-07  
**Status:** Retained for reference only

The original Kubernetes-based minirail implementation has been retired in favor of a simpler VPS/Docker deployment model. The K8s code remains in this directory for reference purposes only and is **not built** by the main application.

## What was retired

- `cmd/minirail/` - Original K8s-based control plane
- `internal/apps/{manifests,apply,store,delete}.go` - K8s manifest builders and operations
- `internal/build/{job,reconcile,trigger}.go` - BuildKit Job management
- `internal/web/{server,actions,pages,logs,webhook,detail}.go` - K8s-dependent web handlers

## Why retire?

The VPS/Docker version offers:
- **10x cost savings** (~$14/month vs ~$80/month)
- **Simpler operations** (no K8s complexity)
- **Faster setup** (10 minutes vs 30+ minutes)
- **Same user-facing features**

## For reference only

This code:
- **Is not compiled** into the main binary
- **Has no tests running** in CI
- **Will not receive updates**
- **May become outdated** as dependencies evolve

## Migration

To migrate from K8s to VPS, see [`docs/architecture/MIGRATION.md`](../docs/architecture/MIGRATION.md).

## History

The K8s version successfully demonstrated the feasibility of a Railway-like platform on DigitalOcean managed services. It served as the proof-of-concept that informed the VPS redesign.

## License

Same as main project: [MIT](../LICENSE)
