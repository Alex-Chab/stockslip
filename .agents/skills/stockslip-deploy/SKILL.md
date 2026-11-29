---
name: stockslip-deploy
description: Production deployment flow for StockSlip (https://stockslip.app) on the shared-apps DigitalOcean droplet - release, verify, rollback, backups, server secrets such as Google sign-in, and Caddy/DNS setup. Use when asked to deploy, release, ship to production, roll back, change production configuration, or troubleshoot the live site.
---

# StockSlip Production Deployment

## Rules
- Deploy only when the user asks for it.
- `shared-apps` also runs the user's other live apps. Touch only `stockslip` resources. Never run `docker system prune`, restart Docker or Caddy (use `reload`), or edit other sites, containers or the host PostgreSQL.
- Always pass `-f deploy/docker-compose.prod.yml`. Its `name: stockslip` matters: another app on the host has a compose project called `deploy`.
- Never set `SEED_DEMO` in production. The demo password is public.
- Never print, copy into the repo, or regenerate `/opt/stockslip/.env`. A new `AUTH_ENCRYPTION_KEY` breaks enrolled TOTP; a new `POSTGRES_PASSWORD` does not change the password of the existing database.

## Production facts
| Item | Value |
|---|---|
| URL | `https://stockslip.app` (`www` redirects to it) |
| Server | `shared-apps`, DigitalOcean lon1 |
| SSH | `prod_ssh`, defined in `deploy/server.local.sh` (git-ignored; template `deploy/server.example.sh`). `sudo` is needed for Docker |
| Code | `/opt/stockslip`, a copy of the source, **not** a git checkout |
| Containers | `stockslip-app-1` on `127.0.0.1:8102`, `stockslip-db-1` (PostgreSQL 16, not published) |
| Data | Docker volume `stockslip_pgdata` (never run `down -v` on the server) |
| Proxy | Host Caddy, `/etc/caddy/sites/stockslip.caddy` |
| Backups | `/etc/cron.d/stockslip-backup`, 03:15 server time, to `/opt/stockslip/backups`, kept 14 days |
| DNS | DigitalOcean zone `stockslip.app` (`@` A record, `www` CNAME) |

## Release flow
Run from the repository root. If `deploy/server.local.sh` is missing, ask the user for the SSH details.

### 1. Check locally
```bash
go build ./... && go vet ./... && go test ./...
git status --short
```
Stop if anything fails. The working tree is what gets deployed, including uncommitted and untracked files (ignored files are left out), so tell the user about uncommitted changes. If a static asset changed, confirm its `?v=` and the service worker `CACHE_NAME` were bumped (see the `stockslip-domain` skill).

### 2. Back up the database and keep the current image
```bash
. deploy/server.local.sh
prod_ssh 'set -e
sudo -n /opt/stockslip/deploy/backup.sh
sudo -n docker tag stockslip:latest stockslip:previous'
```

### 3. Upload the source
Upload to an empty staging directory, then sync with `--delete` so that files removed from the repo are also removed on the server. `.env` and `backups/` are preserved.
```bash
. deploy/server.local.sh
git ls-files -co --exclude-standard \
  | grep -vE '^(\.claude|\.agents)/' \
  | while IFS= read -r f; do [ -f "$f" ] && printf '%s\n' "$f"; done \
  | COPYFILE_DISABLE=1 tar --no-xattrs -czf - -T - \
  | prod_ssh 'set -e
    stage=$(mktemp -d)
    trap "rm -rf \"$stage\"" EXIT
    tar -xzf - -C "$stage"
    test -f "$stage/go.mod" && test -f "$stage/deploy/docker-compose.prod.yml"
    rsync -rlpt --delete --exclude=/.env --exclude=/backups/ "$stage"/ /opt/stockslip/
    chmod 755 /opt/stockslip'
```

### 4. Build and restart
```bash
. deploy/server.local.sh
prod_ssh 'cd /opt/stockslip && sudo -n docker compose -f deploy/docker-compose.prod.yml --env-file .env up -d --build --wait --wait-timeout 180'
```
A failed build leaves the running containers untouched. Migrations run when the app starts.

### 5. Verify
```bash
. deploy/server.local.sh
curl -fsS https://stockslip.app/health
curl -s -o /dev/null -w '%{http_code}\n' https://stockslip.app/login
curl -s https://stockslip.app/login | grep -c 'demo1234'          # must be 0
curl -s https://stockslip.app/signup | grep -c 'auth/google/start' # must be 1
prod_ssh 'sudo -n docker ps --format "{{.Names}} {{.Status}}"; sudo -n docker logs --since 5m stockslip-app-1 2>&1 | tail -30'
```

### 6. Only if `deploy/stockslip.caddy` or the cron file changed
```bash
. deploy/server.local.sh
prod_ssh 'set -e
site=/etc/caddy/sites/stockslip.caddy
sudo -n cp "$site" /tmp/stockslip.caddy.old
sudo -n install -m 644 /opt/stockslip/deploy/stockslip.caddy "$site"
if sudo -n caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile; then
  sudo -n systemctl reload caddy
else
  sudo -n cp /tmp/stockslip.caddy.old "$site"; echo "invalid config, previous file restored"; exit 1
fi
sudo -n install -m 644 /opt/stockslip/deploy/stockslip-backup.cron /etc/cron.d/stockslip-backup'
```
After a reload, check that the other sites listed in `/etc/caddy/sites/` still respond.

## Rollback
```bash
. deploy/server.local.sh
prod_ssh 'cd /opt/stockslip && sudo -n docker tag stockslip:previous stockslip:latest && sudo -n docker compose -f deploy/docker-compose.prod.yml --env-file .env up -d --no-build --wait app'
```
This restores the app image only. The source in `/opt/stockslip` stays at the newer version, and migrations are not reverted. Restoring a database dump overwrites newer data, so ask the user first:
```bash
cd /opt/stockslip
sudo docker compose -f deploy/docker-compose.prod.yml --env-file .env stop app
sudo cat backups/<file>.dump | sudo docker exec -i stockslip-db-1 pg_restore --clean --if-exists --single-transaction -U stockslip -d stockslip
sudo docker compose -f deploy/docker-compose.prod.yml --env-file .env start app
```

## Configuration changes
Variables the app receives are listed under `environment` in `deploy/docker-compose.prod.yml`; a new variable must be added there **and** in `/opt/stockslip/.env` if it is a secret. Apply changes with `up -d --wait app`.

**Google sign-in:** the buttons on `/login` and `/signup` appear only when both `GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET` are set. The OAuth client must list `https://stockslip.app/auth/google/callback` as an authorized redirect URI. To copy both values from the local `.env` without displaying them:
```bash
. deploy/server.local.sh
grep -E '^GOOGLE_CLIENT_(ID|SECRET)=' .env | prod_ssh 'set -eu; cd /opt/stockslip; umask 077
new=$(cat); [ "$(printf "%s\n" "$new" | grep -c "^GOOGLE_CLIENT_")" = 2 ] || { echo "expected two values"; exit 1; }
cp -p .env .env.bak
{ grep -vE "^GOOGLE_CLIENT_(ID|SECRET)=" .env.bak; printf "%s\n" "$new"; } > .env
sudo -n docker compose -f deploy/docker-compose.prod.yml --env-file .env up -d --wait app
rm .env.bak'
```

## Rebuilding the server from nothing
See "Production" in `README.md`. Also needed: the DNS records above, Docker, host Caddy with `import /etc/caddy/sites/*.caddy` and a `(common)` snippet, and the original `AUTH_ENCRYPTION_KEY` if restoring a dump.
