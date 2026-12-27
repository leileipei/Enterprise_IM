#!/bin/sh
# Restore a logical backup produced by backup.sh into a target database.
#
#   Required env:  IM_DATABASE_URL  full postgres:// DSN of the TARGET database
#                  BACKUP_FILE      path to the .sql dump to restore
#
# The dump is a full pg_dump (schema + data). For disaster recovery point
# IM_DATABASE_URL at a FRESH, EMPTY database — the dump recreates the schema.
# Restoring over a populated database fails on already-existing objects; this
# script does not drop anything itself. Run where psql is on PATH.
set -eu

if [ -z "${IM_DATABASE_URL:-}" ]; then
    echo "restore: IM_DATABASE_URL is required" >&2
    exit 2
fi

if [ -z "${BACKUP_FILE:-}" ]; then
    echo "restore: BACKUP_FILE is required" >&2
    exit 2
fi

if [ ! -f "$BACKUP_FILE" ]; then
    echo "restore: backup file $BACKUP_FILE not found" >&2
    exit 2
fi

# A libpq parse error may repeat the supplied DSN. Keep both streams private.
echo "restore: starting"
start=$(date +%s)
psql -X --no-password -v ON_ERROR_STOP=1 -q "$IM_DATABASE_URL" -f "$BACKUP_FILE" >/dev/null 2>&1 || {
    status=$?
    echo "restore: psql failed (exit $status)" >&2
    exit "$status"
}
end=$(date +%s)
elapsed=$((end - start))

echo "restore: complete in ${elapsed}s"
