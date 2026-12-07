-- Creates least-privilege non-superuser Postgres roles required by 23step's
-- forced Row-Level Security (RLS) boot checks.
-- Passwords default to local compose values; override via psql/ALTER ROLE in production.

DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'step23_migrator') THEN
    CREATE ROLE step23_migrator LOGIN PASSWORD 'step23_migrator_change_me' NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'step23_runtime') THEN
    CREATE ROLE step23_runtime LOGIN PASSWORD 'step23_runtime_change_me' NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
  END IF;
END
$$;

GRANT CONNECT, CREATE ON DATABASE step23 TO step23_migrator;
GRANT USAGE, CREATE ON SCHEMA public TO step23_migrator;
GRANT CONNECT ON DATABASE step23 TO step23_runtime;
GRANT USAGE ON SCHEMA public TO step23_runtime;
