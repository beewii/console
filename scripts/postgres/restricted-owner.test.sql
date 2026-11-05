-- TEST ONLY. Bootstraps the postgres-test-restricted service, whose well-known
-- password is published in this repository. The migrations name the owner `console`,
-- and a bootstrap superuser cannot lose SUPERUSER, so this cluster is bootstrapped by
-- another role and makes `console` what production should run: not a superuser, and
-- subject to row security.
CREATE ROLE console LOGIN PASSWORD 'console' NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE;
ALTER DATABASE console OWNER TO console;
