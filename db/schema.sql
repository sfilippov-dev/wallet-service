CREATE TABLE IF NOT EXISTS wallets (
  id uuid PRIMARY KEY,
  balance bigint NOT NULL CHECK (balance >= 0)
);
