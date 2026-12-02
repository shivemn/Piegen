#!/usr/bin/env bash
# Runs the database tests against a real Postgres:
#   1. apply every migration's Up section, run tests/*.sql
#   2. apply every Down section in reverse, check nothing is left
#   3. apply Up again (migrations must be re-runnable after a rollback)
#
# Usage: DATABASE_URL=postgres://user:pass@localhost:5432/db gateway/db/run_sql_tests.sh
# The database should be empty; the script refuses to touch one that has tables.
set -euo pipefail

: "${DATABASE_URL:?set DATABASE_URL to an empty test database}"
here="$(cd "$(dirname "$0")" && pwd)"
psql_() { psql "$DATABASE_URL" -X -q -v ON_ERROR_STOP=1 "$@"; }

section() { # section <file> <Up|Down>: print one goose section
  awk -v want="$2" '/^-- \+goose (Up|Down)/ { on = ($3 == want); next } on' "$1"
}

count_objects() { # tables, views, sequences and functions left in the public schema
  psql_ -tAc "SELECT (SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
                      WHERE n.nspname = 'public' AND c.relkind IN ('r','v','S'))
                   + (SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
                      WHERE n.nspname = 'public')"
}

if [ "$(count_objects)" != "0" ]; then
  echo "refusing to run: the database is not empty" >&2
  exit 1
fi

migrations=("$here"/migrations/*.sql)

echo "== up"
for f in "${migrations[@]}"; do section "$f" Up | psql_; done

echo "== tests"
for t in "$here"/tests/*.sql; do
  echo "-- $(basename "$t")"
  psql_ -o /dev/null -f "$t"
done

echo "-- two drainers at once (SKIP LOCKED)"
psql_ -c "INSERT INTO outbox (topic, payload) SELECT 'piegen.test.event', jsonb_build_object('n', g) FROM generate_series(1, 5) g"
# Drainer A claims three events and holds its locks for two seconds.
psql_ -c "BEGIN; SELECT id FROM outbox WHERE published_at IS NULL ORDER BY id LIMIT 3 FOR UPDATE SKIP LOCKED; SELECT pg_sleep(2); COMMIT;" >/dev/null &
holder=$!
sleep 0.7
# Drainer B, meanwhile, must skip A's rows instead of waiting or taking them.
got="$(psql_ -tAc "SELECT string_agg(payload->>'n', ',' ORDER BY id) FROM (SELECT id, payload FROM outbox WHERE published_at IS NULL ORDER BY id LIMIT 3 FOR UPDATE SKIP LOCKED) c")"
wait "$holder"
psql_ -c "DELETE FROM outbox"
if [ "$got" != "4,5" ]; then
  echo "FAIL: second drainer claimed [$got], want [4,5]" >&2
  exit 1
fi

echo "== down"
for (( i=${#migrations[@]}-1; i>=0; i-- )); do section "${migrations[$i]}" Down | psql_; done
left="$(count_objects)"
if [ "$left" != "0" ]; then
  echo "down migrations left $left objects behind" >&2
  exit 1
fi

echo "== up again"
for f in "${migrations[@]}"; do section "$f" Up | psql_; done
for (( i=${#migrations[@]}-1; i>=0; i-- )); do section "${migrations[$i]}" Down | psql_; done

echo "all database tests passed"
