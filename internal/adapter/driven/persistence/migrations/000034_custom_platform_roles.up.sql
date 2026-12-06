-- Custom platform roles: a role the team defines in the console, with the
-- permissions it grants explicitly. Implications and the catalog stay in
-- code, so a stored key the catalog no longer declares grants nothing. scope
-- names the catalog a role belongs to; only the platform one exists. version
-- changes with every change of a role's name, description or permissions,
-- so an act decided on one definition is refused once another took its place.
CREATE TABLE access_roles (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    scope       text NOT NULL CHECK (scope = 'platform'),
    name        text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 64),
    description text NOT NULL DEFAULT '' CHECK (char_length(description) <= 200),
    version     bigint NOT NULL DEFAULT 1,
    created_by  uuid REFERENCES principals (id) ON DELETE SET NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX access_roles_scope_name_idx ON access_roles (scope, lower(name));
-- Deleting a principal sets the roles it created to NULL through this index.
CREATE INDEX access_roles_created_by_idx ON access_roles (created_by) WHERE created_by IS NOT NULL;

-- Only explicit grants are stored.
CREATE TABLE access_role_permissions (
    role_id    uuid NOT NULL REFERENCES access_roles (id) ON DELETE CASCADE,
    permission text NOT NULL,
    PRIMARY KEY (role_id, permission)
);

REVOKE ALL ON access_roles, access_role_permissions FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON access_roles, access_role_permissions TO console_app;
GRANT SELECT ON access_roles, access_role_permissions TO console_provisioner;

-- A grant holds a built-in role or a custom one, never both, and only a
-- console grant may hold a custom role: configuration and the identity
-- provider name built-in roles. A role a grant holds cannot be deleted.
ALTER TABLE platform_role_assignments
    ALTER COLUMN builtin_role DROP NOT NULL,
    ADD COLUMN custom_role_id uuid REFERENCES access_roles (id) ON DELETE RESTRICT,
    ADD CONSTRAINT platform_role_assignments_one_role CHECK (num_nonnulls(builtin_role, custom_role_id) = 1),
    ADD CONSTRAINT platform_role_assignments_custom_console CHECK (custom_role_id IS NULL OR source = 'console');
CREATE INDEX platform_role_assignments_custom_role_idx ON platform_role_assignments (custom_role_id) WHERE custom_role_id IS NOT NULL;

-- A fold moves a pending principal's custom grant with its built-in ones.
CREATE OR REPLACE FUNCTION fold_pending_principal(pending uuid, survivor uuid)
RETURNS void
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog
AS $$
BEGIN
    IF pending = survivor THEN
        RAISE EXCEPTION 'a principal cannot fold into itself';
    END IF;
    PERFORM 1 FROM public.principals WHERE id IN (pending, survivor) ORDER BY id FOR UPDATE;
    IF EXISTS (SELECT 1 FROM public.external_identities WHERE principal_id = pending)
       OR EXISTS (SELECT 1 FROM public.users WHERE principal_id = pending) THEN
        RAISE EXCEPTION 'principal % is not pending', pending USING ERRCODE = 'P0002';
    END IF;
    IF EXISTS (SELECT 1 FROM public.platform_role_assignments WHERE principal_id = pending AND source = 'console')
       AND EXISTS (SELECT 1 FROM public.platform_role_assignments WHERE principal_id = survivor AND source = 'console') THEN
        RAISE EXCEPTION 'both principals hold a console grant' USING ERRCODE = 'P0002';
    END IF;
    INSERT INTO public.platform_role_assignments (principal_id, source, builtin_role, custom_role_id, granted_by, granted_at)
    SELECT survivor, source, builtin_role, custom_role_id, granted_by, granted_at
    FROM public.platform_role_assignments WHERE principal_id = pending
    ON CONFLICT (principal_id, source) DO NOTHING;
    -- The notice of the pending principal's console grant moves to the
    -- survivor with the grant, at the same verified address: the sign-in that
    -- folds may still be refused, on a tenant host without an account. The row
    -- keeps its id, status, attempts and lease, whatever its status, so a worker
    -- already sending it completes it, and one already sent is not sent again.
    -- The survivor holds no console grant, so its own row is of an earlier,
    -- revoked grant, already out of the queue: it gives way.
    IF EXISTS (SELECT 1 FROM public.access_email_outbox
               WHERE message_type = 'platform_access.send.v1' AND principal_id = pending)
       AND EXISTS (SELECT 1 FROM public.platform_role_assignments WHERE principal_id = pending AND source = 'console') THEN
        DELETE FROM public.access_email_outbox
        WHERE message_type = 'platform_access.send.v1' AND principal_id = survivor;
        UPDATE public.access_email_outbox SET principal_id = survivor, updated_at = now()
        WHERE message_type = 'platform_access.send.v1' AND principal_id = pending;
    END IF;
    DELETE FROM public.principals WHERE id = pending;
END
$$;
