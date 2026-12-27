#!/bin/sh
# Take a consistent logical backup (pg_dump) of the Enterprise IM database and
# record a manifest (label, timestamp, size, SHA256, pg_dump version).
#
#   Required env:  IM_DATABASE_URL  full postgres:// DSN
#                  BACKUP_DIR       output directory (created if missing)
#   Optional env:  BACKUP_LABEL     file label suffix (default: UTC timestamp)
#
# Single-transaction plain-text dump (schema + data). Run where the postgres
# client tools are on PATH (host with postgresql-client, or a postgres image).
#
# SCOPE: this validates backup/restore mechanics and yields an RTO timing
# baseline. A logical dump alone has RPO equal to the interval between dumps;
# meeting a tight RPO (e.g. <= 5 minutes) in production additionally requires
# WAL archiving + point-in-time recovery — see the deployment runbook
# "备份与恢复" section. This script does not configure WAL archiving.
set -eu

if [ -z "${IM_DATABASE_URL:-}" ]; then
    echo "backup: IM_DATABASE_URL is required" >&2
    exit 2
fi

if [ -z "${BACKUP_DIR:-}" ]; then
    echo "backup: BACKUP_DIR is required" >&2
    exit 2
fi

mkdir -p "$BACKUP_DIR"

LABEL="${BACKUP_LABEL:-$(date -u +%Y%m%dT%H%M%SZ)}"
OUT="$BACKUP_DIR/enterprise_im-$LABEL.sql"
MANIFEST="$BACKUP_DIR/enterprise_im-$LABEL.manifest.txt"

if [ -e "$OUT" ]; then
    echo "backup: refusing to overwrite existing $OUT" >&2
    exit 3
fi

# A libpq parse error may repeat the supplied DSN. Keep both streams private.
echo "backup: starting"
start=$(date +%s)
pg_dump --no-password --format=plain --file="$OUT" "$IM_DATABASE_URL" >/dev/null 2>&1 || {
    status=$?
    echo "backup: pg_dump failed (exit $status)" >&2
    exit "$status"
}
end=$(date +%s)
elapsed=$((end - start))

size=$(wc -c < "$OUT" | tr -d ' ')
if command -v sha256sum >/dev/null 2>&1; then
    sha=$(sha256sum "$OUT" | awk '{print $1}')
else
    sha=$(shasum -a 256 "$OUT" | awk '{print $1}')
fi
version=$(pg_dump --version 2>/dev/null | awk '{print $3}')

{
    echo "label=$LABEL"
    echo "created_utc=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    echo "file=$(basename "$OUT")"
    echo "size_bytes=$size"
    echo "sha256=$sha"
    echo "dump_seconds=$elapsed"
    echo "pg_dump_version=$version"
} > "$MANIFEST"

echo "backup: complete in ${elapsed}s, size=${size} bytes"
echo "backup: manifest at $MANIFEST"
