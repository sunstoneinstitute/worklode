#!/usr/bin/env bash
# Start what this repository's tests need, for worker.sh: Postgres with
# pgvector, as the sandbox's own user, on the address and with the superuser
# that TEST_POSTGRES_DSN defaults to.
#
#   worklode-services <scratch directory>
set -euo pipefail

data=$1/postgres
cp -r /usr/share/worklode/postgres "$data"
chmod 700 "$data"
# It dies with the sandbox and nothing reads it again, so it never syncs. The
# tests of many packages at once take more than the usual 100 connections.
postgres -D "$data" -c listen_addresses=localhost -c unix_socket_directories=/tmp \
  -c max_connections=400 \
  -c fsync=off -c synchronous_commit=off -c full_page_writes=off -c jit=off \
  >"$1/postgres.log" 2>&1 &
for _ in {1..100}; do
  pg_isready --quiet --host localhost && exit 0
  sleep 0.1
done
echo "worker: Postgres did not start" >&2
tail -n 20 "$1/postgres.log" >&2
exit 1
