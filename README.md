# Wallet
Go, PostgreSQL. Amounts are positive integer minor units. New wallets are created on first deposit. Reads and withdrawals on missing wallets return 404. Invalid input returns 400, insufficient funds and overflow return 409. Every POST is a new operation. Never blindly retry a write after a network timeout.

## Run from a clean checkout

Use Docker with Compose v2.24+ and curl. Run these commands at the repository root.
Copy the example once. Keep the local demo credentials out of version control.

    cp config.env.example config.env
    docker compose --env-file config.env up --build --wait
    curl -i http://127.0.0.1:8080/api/v1/wallet -H 'Content-Type: application/json' -d '{"valletId":"11111111-1111-4111-8111-111111111111","operationType":"DEPOSIT","amount":1000}'
    curl -i http://127.0.0.1:8080/api/v1/wallets/11111111-1111-4111-8111-111111111111

Compose waits for a read through the API to PostgreSQL before returning.
Both calls return 200 and a balance of 1000 on a fresh volume. POST also accepts
`walletId`. Use `WITHDRAW` to debit. Malformed UUIDs, unknown fields, invalid
operations and nonpositive amounts return 400. A database outage returns 503.

Compose reads `config.env` for both services. Set `HTTP_PORT` there to change
the API port and adjust the URLs above. Exported shell variables take precedence
for Compose interpolation. Keep `PGHOST=db` for the bundled PostgreSQL.
Only the API is published on loopback. This local stack has no authentication.

    docker compose --env-file config.env down
    docker compose --env-file config.env up --wait
    curl -i http://127.0.0.1:8080/api/v1/wallets/11111111-1111-4111-8111-111111111111

The named volume preserves the balance. PostgreSQL applies `db/schema.sql` and
initial credentials only on an empty volume. Use `down` to stop the stack.
Adding `-v` deletes the database.

## Verify

For the integration suite use Go 1.25.3+ and set `TEST_DSN` to a dedicated
test PostgreSQL instance. The database tests skip without it.

    go vet -tags load -p 1 ./...
    go test -race -p 1 -parallel 1 -count=1 -v ./...

With the disposable Compose stack running, run the load test separately.

    go test -tags load -p 1 -parallel 1 -count=1 -v -run '^TestLoad$' .

The test funds a new UUID with 30000, then schedules one POST per millisecond
for 30 seconds, alternating 15000 deposits of 2 with 15000 withdrawals of 1.
It checks all 30000 responses, reconciles balance changes and requires 45000
from both GET and a direct PostgreSQL query. It reports write and completion
rates, p95/p99 from scheduled time to response, and delay until the HTTP write.
The last write and all responses must finish within the 31-second limit.
The p99 write delay must stay below 100 ms and every write delay below one second.

## Delivery

GitHub Actions runs the suite, Compose build, load test and persistence check
on branch pushes, PRs to main and `v*` tags. On a fresh database it also checks
for one insert, 30000 updates and no deletes in `pg_stat_user_tables`.
Only a successful `v*` tag push
publishes the tested image to `ghcr.io/<owner>/<repository>:<commit-sha>`.
