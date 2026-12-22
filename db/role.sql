\getenv password WALLET_PASSWORD
CREATE ROLE wallet_api LOGIN PASSWORD :'password';
GRANT SELECT, INSERT, UPDATE (balance) ON wallets TO wallet_api;
