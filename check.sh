#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
case ${1:-full} in
  integration|full) ;;
  *) echo "Usage: bash check.sh [integration|full]" >&2; exit 2 ;;
esac

log=$(mktemp)
cleanup() {
  local status=$1
  if [[ -n ${db:-} ]]; then docker rm -f "$db" >/dev/null || status=1; fi
  if [[ $stack == yes ]]; then
    if [[ $1 != 0 ]]; then compose logs || true; fi
    compose down -v || status=1
  fi
  rm -f "$log" || status=1
  exit "$status"
}
db=
stack=no
trap 'cleanup "$?"' EXIT

run_tests() {
  local required=$1
  shift
  go test -p 1 -parallel 1 -count=1 -v "$@" . | tee "$log"
  if grep -qE '^[[:space:]]*--- SKIP:' "$log"; then
    echo "Skipped tests are not allowed" >&2
    exit 1
  fi
  for name in $required; do
    grep -qE "^[[:space:]]*--- PASS: $name " "$log" || { echo "Missing PASS for $name" >&2; exit 1; }
  done
}

files=$(gofmt -l .)
[[ -z $files ]] || { echo "$files"; exit 1; }
go vet -tags load -p 1 ./...

db=$(docker run -d --rm -p 127.0.0.1::5432 -e POSTGRES_PASSWORD=test postgres:17-alpine)
for i in {1..30}; do
  if docker exec "$db" pg_isready -h 127.0.0.1 -U postgres >/dev/null; then break; fi
  if [[ $i == 30 ]]; then echo "PostgreSQL is not ready" >&2; exit 1; fi
  sleep 1
done
address=$(docker port "$db" 5432/tcp)
[[ $address =~ ^127\.0\.0\.1:[0-9]+$ ]]
export TEST_DSN="postgres://postgres:test@$address/postgres?sslmode=disable"
run_tests 'TestHealthcheck TestHistory TestAPI TestAPIInvalidFields TestAPIRoutes TestStore
  TestDatabaseWaits TestDatabaseWaits/pool TestDatabaseWaits/deadline TestDatabaseWaits/cancel' -race
docker rm -f "$db" >/dev/null
db=
if [[ ${1:-full} == integration ]]; then exit 0; fi

unset POSTGRES_USER POSTGRES_DB POSTGRES_PASSWORD WALLET_PASSWORD PGHOST PGPORT PGSSLMODE
export COMPOSE_PROJECT_NAME="wallet-check-$$-$RANDOM" COMPOSE_ENV_FILES=config.env.example
export HTTP_PORT=${CHECK_PORT:-18080}
compose() {
  docker compose -f compose.yaml --env-file "$COMPOSE_ENV_FILES" "$@"
}
query() {
  compose exec -T db sh -ec 'psql -XAt -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "$1"' sh "$1"
}
compose config --quiet
stack=yes
compose up --build --wait
run_tests 'TestPacing TestLateStart TestQueuedWrite TestLoad' -tags load -run '^(TestPacing|TestLateStart|TestQueuedWrite|TestLoad)$'

sql="SELECT id FROM wallets WHERE balance = 45000"
id=$(query "$sql")
[[ $id =~ ^[0-9a-f-]{36}$ ]]
# PostgreSQL statistics can lag behind committed writes.
for i in {1..30}; do
  counts=$(query "SELECT n_tup_ins,n_tup_upd,n_tup_del FROM pg_stat_user_tables WHERE relname='wallets'")
  echo "PostgreSQL inserts|updates|deletes ($i/30) = $counts"
  if [[ $counts == '1|30000|0' ]]; then break; fi
  sleep 1
done
[[ $counts == '1|30000|0' ]]

run_tests 'TestLoadHistory TestOverdraft' -tags load -run '^(TestLoadHistory|TestOverdraft)$'
compose down
compose up --wait
restored=$(query "$sql")
[[ $restored == "$id" ]]
curl -fsS "http://127.0.0.1:$HTTP_PORT/api/v1/wallets/$id" |
  jq -e --arg id "$id" '.walletId == $id and .balance == 45000'
if [[ ${GITHUB_EVENT_NAME:-} == push && ${GITHUB_REF:-} == refs/tags/v* ]]; then
  docker tag "$(compose images -q api)" wallet:checked
fi
