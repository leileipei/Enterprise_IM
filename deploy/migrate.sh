#!/bin/sh
# Apply all up-migrations in numeric order against a fresh Enterprise IM
# database. Intended to run once, before the API starts (see deploy/
# docker-compose.yml "migrate" service).
#
#   Required env:  IM_DATABASE_URL  full postgres:// DSN
#   Optional env:  MIGRATIONS_DIR   default /migrations
#
# FRESH DATABASES ONLY. The migrations are not idempotent (they CREATE TABLE /
# CREATE EXTENSION without IF NOT EXISTS guards everywhere). Re-running against
# an existing database fails on the first already-applied script. An existing
# deployment must reconcile which migrations are already applied and run only
# the remaining ones by hand; do NOT point this script at a live database.
#
# Runs as the postgres superuser because the first migration creates the
# btree_gist extension. Production API connections should use a separate,
# least-privilege role (see the deployment runbook).
set -eu

MIGRATIONS_DIR="${MIGRATIONS_DIR:-/migrations}"

if [ -z "${IM_DATABASE_URL:-}" ]; then
    echo "migrate: IM_DATABASE_URL is required" >&2
    exit 2
fi

if [ ! -d "$MIGRATIONS_DIR" ]; then
    echo "migrate: migrations directory $MIGRATIONS_DIR not found" >&2
    exit 2
fi

count=0
for f in "$MIGRATIONS_DIR"/*.up.sql; do
    # Glob with no match yields the literal pattern; guard against it.
    [ -e "$f" ] || { echo "migrate: no *.up.sql found in $MIGRATIONS_DIR" >&2; exit 2; }
    name=$(basename "$f")
    echo "migrate: applying $name"
    psql "$IM_DATABASE_URL" -v ON_ERROR_STOP=1 -q -f "$f"
    count=$((count + 1))
done

echo "migrate: complete, applied $count migration(s)"