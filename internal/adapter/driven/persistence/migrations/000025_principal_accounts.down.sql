-- A restricted owner goes back to seeing no account from these functions: tenant
-- sign-in stops, and orphan maintenance detaches accounts. Stop the workers before
-- rolling back on such a deployment.
DROP POLICY users_owner_attach ON users;
DROP POLICY users_owner_read ON users;
