#!/usr/bin/env bash
# Run the restore check's damage tests against a Postgres of their own.
#
# They damage database files, and reading such a file can stop the server. So
# they never use TEST_POSTGRES_DSN, which other tests share (docs/backups.md).
set -euo pipefail
cd "$(dirname "$0")/.."

name="worklode-damage-$$-${GITHUB_RUN_ID:-local}"
docker run -d --rm --name "$name" -p 127.0.0.1::5432 -e POSTGRES_PASSWORD=postgres \
  pgvector/pgvector:pg17 -c fsync=off >/dev/null
trap 'docker rm -f "$name" >/dev/null' EXIT

address=$(docker port "$name" 5432/tcp | head -n1)
for _ in $(seq 1 60); do
  # Over TCP: the image's setup phase listens on its socket only.
  if docker exec "$name" pg_isready -q -h 127.0.0.1 -U postgres; then ready=1; break; fi
  sleep 1
done
[ -n "${ready:-}" ] || { echo "the test server did not start" >&2; exit 1; }

TEST_DAMAGE_POSTGRES_DSN="postgres://postgres:postgres@$address/postgres?sslmode=disable" \
  go test -trimpath -count=1 ./internal/restorecheck -run '^TestDamage' "$@"
