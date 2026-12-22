# Wallet
Go, PostgreSQL. Amounts are positive integer minor units. New wallets are created on first deposit. Reads and withdrawals on missing wallets return 404. Invalid input returns 400, insufficient funds and overflow return 409. Every POST is a new operation. Never blindly retry a write after a network timeout.
