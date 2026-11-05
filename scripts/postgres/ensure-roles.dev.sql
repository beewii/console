-- DEVELOPMENT ONLY. This script sets well-known passwords that are published in
-- this repository, and it resets them on every run. Never run it against a
-- shared or production cluster: create runtime roles there yourself before
-- applying migrations 000004 and 000011. See the deployment section of README.md.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'console_app') THEN
        CREATE ROLE console_app LOGIN PASSWORD 'console_app' NOBYPASSRLS;
    ELSE
        ALTER ROLE console_app LOGIN PASSWORD 'console_app' NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'console_provisioner') THEN
        CREATE ROLE console_provisioner LOGIN PASSWORD 'console_provisioner' NOBYPASSRLS;
    ELSE
        ALTER ROLE console_provisioner LOGIN PASSWORD 'console_provisioner' NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'console_webhook') THEN
        CREATE ROLE console_webhook LOGIN PASSWORD 'console_webhook' NOBYPASSRLS;
    ELSE
        ALTER ROLE console_webhook LOGIN PASSWORD 'console_webhook' NOBYPASSRLS;
    END IF;
    -- No effect where console is the bootstrap superuser, as in `make dev`: row security
    -- never binds a superuser. postgres-test-restricted runs the real posture.
    ALTER ROLE console NOBYPASSRLS;
END $$;

SELECT format('GRANT CONNECT ON DATABASE %I TO console_app, console_provisioner, console_webhook', current_database()) \gexec
GRANT USAGE ON SCHEMA public TO console_app, console_provisioner, console_webhook;
