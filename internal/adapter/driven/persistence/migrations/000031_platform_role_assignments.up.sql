-- Platform roles by source. A principal holds at most one row per source:
-- config, the CONSOLE_PLATFORM_ADMIN_EMAILS list, which always grants
-- admin:platform; idp, the identity provider claim; console, a grant made in
-- the console. A sign-in rewrites the config and idp rows only, and the
-- startup synchronization the config rows only. The effective roles are the
-- distinct roles of all rows. principals.platform_role stays as an
-- admin:platform copy for replicas that still read it, until it is dropped.
CREATE TABLE platform_role_assignments (
    principal_id uuid NOT NULL REFERENCES principals (id) ON DELETE CASCADE,
    source       text NOT NULL CHECK (source IN ('config', 'idp', 'console')),
    builtin_role text NOT NULL CHECK (builtin_role IN ('admin:platform', 'operator:platform')),
    granted_by   uuid REFERENCES principals (id) ON DELETE SET NULL,
    granted_at   timestamptz NOT NULL,
    PRIMARY KEY (principal_id, source),
    CONSTRAINT platform_role_assignments_config_admin CHECK (source <> 'config' OR builtin_role = 'admin:platform')
);
-- Deleting a principal sets the grants it issued to NULL through this index.
CREATE INDEX platform_role_assignments_granted_by_idx ON platform_role_assignments (granted_by) WHERE granted_by IS NOT NULL;

-- Until now the only source was the identity provider claim.
INSERT INTO platform_role_assignments (principal_id, source, builtin_role, granted_at)
SELECT id, 'idp', platform_role, updated_at FROM principals WHERE platform_role = 'admin:platform';

REVOKE ALL ON platform_role_assignments FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON platform_role_assignments TO console_app;
GRANT SELECT ON platform_role_assignments TO console_provisioner;

-- A principal holding a platform role is not an orphan, even without an
-- account. The platform_role guard stays for replicas that still write it.
-- Every assignment writer locks the principal first. A single DELETE that
-- waited on that lock would recheck the new row version against its old
-- snapshot, which misses the assignment committed meanwhile. So the purge
-- locks its candidates, skipping any principal a writer holds, and checks
-- them again in a second statement, whose snapshot is fresh.
CREATE OR REPLACE FUNCTION delete_orphan_principals(older_than timestamptz)
RETURNS bigint
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog
AS $$
DECLARE
    candidates uuid[];
    removed bigint;
BEGIN
    SELECT coalesce(array_agg(c.id), '{}') INTO candidates FROM (
        SELECT p.id FROM public.principals p
        WHERE p.platform_role IS NULL
          AND p.updated_at < older_than
          AND NOT EXISTS (SELECT 1 FROM public.users u WHERE u.principal_id = p.id)
          AND NOT EXISTS (SELECT 1 FROM public.platform_role_assignments a WHERE a.principal_id = p.id)
        FOR UPDATE OF p SKIP LOCKED
    ) c;
    DELETE FROM public.principals p
    WHERE p.id = ANY (candidates)
      AND p.platform_role IS NULL
      AND p.updated_at < older_than
      AND NOT EXISTS (SELECT 1 FROM public.users u WHERE u.principal_id = p.id)
      AND NOT EXISTS (SELECT 1 FROM public.platform_role_assignments a WHERE a.principal_id = p.id);
    GET DIAGNOSTICS removed = ROW_COUNT;
    RETURN removed;
END
$$;

-- fold_pending_principal merges a pending principal, created for a configured
-- address before anyone signed in with it, into the principal of the identity
-- that now carries that verified address. A pending principal has no identity
-- and no account in any status; the owner reads accounts past forced row
-- security, which the caller cannot. Its grants move to the survivor, unless
-- the survivor already holds that source, and it is deleted. Two console
-- grants are a conflict a person must settle: the fold refuses them.
CREATE FUNCTION fold_pending_principal(pending uuid, survivor uuid)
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
    INSERT INTO public.platform_role_assignments (principal_id, source, builtin_role, granted_by, granted_at)
    SELECT survivor, source, builtin_role, granted_by, granted_at
    FROM public.platform_role_assignments WHERE principal_id = pending
    ON CONFLICT (principal_id, source) DO NOTHING;
    DELETE FROM public.principals WHERE id = pending;
END
$$;
ALTER FUNCTION fold_pending_principal(uuid, uuid) OWNER TO console;
REVOKE ALL ON FUNCTION fold_pending_principal(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION fold_pending_principal(uuid, uuid) TO console_app;
