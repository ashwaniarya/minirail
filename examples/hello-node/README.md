# hello-node

Simple Node.js demo app for minirail.

## What it does

- Responds on PORT env var (default 8080)
- Shows if DATABASE_URL is configured
- Returns JSON with timestamp and app info

## Deploy to minirail

1. Create app in minirail dashboard
2. Set repo: `https://github.com/yourusername/minirail` (or your fork)
3. Set root: `examples/hello-node`
4. Type: `web`
5. Deploy!

## Test locally

```bash
docker build -t hello-node .
docker run -p 8080:8080 hello-node
curl http://localhost:8080
```
