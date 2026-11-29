#!/bin/sh
# Dumps the StockSlip database to ./backups and keeps 14 days of dumps.
# Restore with: pg_restore --clean --if-exists -U stockslip -d stockslip <file>
set -eu
cd "$(dirname "$0")/.."
umask 077
mkdir -p backups
out="backups/stockslip-$(date -u +%Y%m%d-%H%M%S).dump"
trap 'rm -f "$out.partial"' EXIT
docker compose -f deploy/docker-compose.prod.yml --env-file .env exec -T db \
  pg_dump -U stockslip -d stockslip -Fc > "$out.partial"
mv "$out.partial" "$out"
find backups -name 'stockslip-*.dump' -mtime +14 -delete
echo "backup written: $out"
