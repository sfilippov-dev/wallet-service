# Wallet

A Go HTTP service for deposits, withdrawals and balance queries. PostgreSQL 17
stores each wallet as a UUID and a nonnegative 64-bit integer balance.

## Run from a clean checkout

Install Docker with Compose v2.24+ and curl. Run the following at the repository
root. Copy the example once and keep the local demo credentials out of Git.

    cp config.env.example config.env
    docker compose --env-file config.env up --build --wait

Compose waits for the API to read from PostgreSQL. Only the HTTP port is
published, on loopback. This local demo has no client authentication.

## API

Use positive integer amounts in minor units, up to 9223372036854775807.
The first deposit creates the wallet. Each POST is a new operation.
These examples assume a fresh wallet.

### Deposit

    curl -i http://127.0.0.1:8080/api/v1/wallet -H 'Content-Type: application/json' -d '{"valletId":"11111111-1111-4111-8111-111111111111","operationType":"DEPOSIT","amount":1000}'

HTTP 200

    {"balance":1000,"walletId":"11111111-1111-4111-8111-111111111111"}

### Withdraw

    curl -i http://127.0.0.1:8080/api/v1/wallet -H 'Content-Type: application/json' -d '{"walletId":"11111111-1111-4111-8111-111111111111","operationType":"WITHDRAW","amount":400}'

HTTP 200

    {"balance":600,"walletId":"11111111-1111-4111-8111-111111111111"}

### Read the balance

    curl -i http://127.0.0.1:8080/api/v1/wallets/11111111-1111-4111-8111-111111111111

HTTP 200

    {"balance":600,"walletId":"11111111-1111-4111-8111-111111111111"}

POST accepts either `valletId` or `walletId`. If both appear they must identify
the same UUID, ignoring case. Use a single JSON object of at most 4096 bytes.
Each field may appear once. Responses use lowercase UUIDs.

| HTTP | JSON error | When |
|---|---|---|
| 400 | `{"error":"invalid wallet request"}` | Invalid UUID, body, field, operation or amount |
| 404 | `{"error":"wallet not found"}` | Read or withdrawal before the first deposit |
| 409 | `{"error":"insufficient funds or balance overflow"}` | Withdrawal exceeds the balance or deposit exceeds the limit |
| 503 | `{"error":"database unavailable"}` | Database error or timeout |

Unknown routes and unsupported methods use Go's standard 404 and 405 responses.
A timeout or lost response can leave a write's outcome unknown. The API has
no idempotency key. Do not automatically retry a POST.

## Configuration and data

Set values in `config.env`. Exported shell variables override Compose values.

| Variable | Purpose |
|---|---|
| HTTP_PORT | HTTP port, default 8080. Adjust the example URLs if changed |
| POSTGRES_USER, POSTGRES_PASSWORD | PostgreSQL bootstrap account, available only to the database container |
| POSTGRES_DB | Database name |
| WALLET_PASSWORD | Separate password for the limited `wallet_api` login |
| PGHOST, PGPORT, PGSSLMODE | Use `db`, `5432`, `disable` on the private Compose network |

The API can read and insert wallets and update only the balance column.
PostgreSQL applies the schema and credentials only on an empty volume.
To stop and restart while keeping data, run

    docker compose --env-file config.env down
    docker compose --env-file config.env up --wait

Adding `-v` to `down` deletes the database. For a volume from the earlier
single-user setup, keep the original bootstrap settings and add a distinct
`WALLET_PASSWORD` to `config.env`. With the old stack stopped and the
`wallet_api` role still absent, run the following once before normal startup.

    docker compose --env-file config.env up -d --wait db
    docker compose --env-file config.env exec -T db sh -ec 'psql -X -1 -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -f /docker-entrypoint-initdb.d/02-role.sql'
    docker compose --env-file config.env up --build --wait

New demo databases disable temporary tables for `PUBLIC`. The upgrade only
adds the API role and its table grants. It preserves existing `PUBLIC`
privileges, which the new login also inherits.

## Concurrency and shutdown

A deposit uses one conditional upsert. PostgreSQL serializes updates to the
same wallet and checks for overflow before adding. A withdrawal locks the row
with `FOR UPDATE`, checks available funds and updates in one statement.
The result distinguishes a missing wallet from insufficient funds.

Each database call gets a three-second context including time waiting for
one of 12 connections. Client cancellation also cancels the query. The driver
allows 500 ms for cancellation before cutting off network I/O. Connections
have a two-second setup timeout and PostgreSQL limits statements to 3.5 s.
SIGTERM and SIGINT stop new requests and allow active requests up to 15 s
to finish before closing the pool. Compose allows 20 s for shutdown.

## Verify

Use Bash, Docker with Compose, Go 1.25.3+ and a C compiler for the race detector.
The full check also needs curl, jq and a free loopback port (18080 by default,
override with `CHECK_PORT`). Neither command needs a local config file.

    bash check.sh integration
    bash check.sh

The first command checks formatting, runs vet and executes race tests against
a disposable PostgreSQL on a dynamically assigned loopback port. The second
includes these checks, then runs the following scenarios on a separate
Compose project with its own volume. Both commands fail on skipped tests
or missing required results. Plain `go test` skips database tests without
`TEST_DSN`. Only point that variable at a disposable test database.

| Scenario | Starting balance | Operations on one UUID | Expected balance |
|---|---:|---|---:|
| TestLoad | 30000 | 15000 deposits of 2 alternating with 15000 withdrawals of 1 | 45000 |
| TestLoadHistory | 15000 | 15000 deposits of 30001 alternating with 15000 withdrawals of 1 | 450015000 |
| TestOverdraft | 100 | 100 simultaneous withdrawals of 3, exactly 33 successes and 67 conflicts | 1 |

Each load profile schedules 1000 POSTs/s for 30 s. It requires 30000 valid
HTTP 200 responses and checks the final balance through GET and SQL.
The first checks that all transitions form a connected, balanced history.
In the second, dividing each returned balance by 30001 gives the deposit
count and subtracting the remainder from 15000 gives the withdrawal count.
Their sum identifies a unique position. The test checks every position,
the corresponding amount and the order of non-overlapping requests.

The generator schedules one write per millisecond. It waits for the HTTP
transport to confirm each write while responses remain concurrent. To limit
catch-up after short pauses, at most five writes can occur in any 4 ms window.
The test fails before starting a new request if 1000 are still in flight.
If dispatch or write confirmation falls 50 ms behind schedule, the test
also fails and stops issuing requests. It requests cancellation of any
unconfirmed write and collects responses to confirmed writes. A missing
confirmation cannot rule out a committed operation. All 30000 responses
must be valid HTTP 200 and finish in under 31 s.

Logs separate dispatch lag, time to write and time from write to response.
They include p95, p99 and maximum delays, actual writes per second, completion
rate and the first 5xx time if applicable. The in-flight limit can
be reached when earlier requests are slow to complete.

The full check waits for exactly one insert, 30000 updates and zero deletes
after the first scenario and checks persistence after container recreation.

To run just the load scenarios on an already running disposable demo stack
with `config.env`, run

    go test -tags load -p 1 -parallel 1 -count=1 -v -run '^(TestLoad|TestLoadHistory|TestOverdraft)$' .

This creates three wallets. The full check removes its own test containers
and volume on exit.

## Delivery

GitHub Actions runs the full check on branch pushes, PRs to main and `v*`
tags. Only a successful `v*` tag push publishes the verified image to
`ghcr.io/<owner>/<repository>:<commit-sha>`.
