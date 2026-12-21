-- Initialize separate checkout and payment ledger databases on PostgreSQL 18.
-- Local/CI demo initialization only — never reuse these credentials in production.
CREATE DATABASE checkout_db;
CREATE DATABASE payment_db;

CREATE USER checkout_app WITH PASSWORD 'checkout_local_dev_only';
CREATE USER payment_app WITH PASSWORD 'payment_local_dev_only';
CREATE USER faultline_ro WITH PASSWORD 'faultline_ro_local_dev_only';

GRANT ALL PRIVILEGES ON DATABASE checkout_db TO checkout_app;
GRANT ALL PRIVILEGES ON DATABASE payment_db TO payment_app;

\connect checkout_db
GRANT USAGE, CREATE ON SCHEMA public TO checkout_app;
GRANT USAGE ON SCHEMA public TO faultline_ro;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO faultline_ro;
ALTER DEFAULT PRIVILEGES FOR ROLE checkout_app IN SCHEMA public GRANT SELECT ON TABLES TO faultline_ro;
ALTER ROLE faultline_ro SET default_transaction_read_only = on;
ALTER ROLE faultline_ro SET statement_timeout = '5s';

\connect payment_db
GRANT USAGE, CREATE ON SCHEMA public TO payment_app;
GRANT USAGE ON SCHEMA public TO faultline_ro;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO faultline_ro;
ALTER DEFAULT PRIVILEGES FOR ROLE payment_app IN SCHEMA public GRANT SELECT ON TABLES TO faultline_ro;
