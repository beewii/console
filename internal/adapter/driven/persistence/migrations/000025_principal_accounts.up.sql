-- Four functions run as the owner and resolve one person's accounts across tenants:
-- list_active_principal_tenants, resolve_active_principal_account,
-- attach_principal_accounts and delete_orphan_principals. Under forced row security,
-- with no tenant in scope and an owner that is neither a superuser nor BYPASSRLS, they
-- saw no account at all: nobody could sign in, and every principal read as an orphan,
-- which deleted it and detached its accounts. Their callers are unscoped by design.
--
-- The exception covers reading and attaching only, for the one role that already owns
-- this table and could lift FORCE. Inserting and deleting stay under the tenant's
-- scope. Every function that owns a tenant's data filters by tenant itself, and the
-- roles that serve traffic stay under users_tenant_policy.
CREATE POLICY users_owner_read ON users FOR SELECT TO console USING (true);
CREATE POLICY users_owner_attach ON users FOR UPDATE TO console USING (true) WITH CHECK (true);
