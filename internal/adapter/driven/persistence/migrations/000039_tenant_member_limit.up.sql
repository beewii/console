-- A tenant may carry a limit on its active members, set by a platform plugin
-- through SetTenantLimits: 0 means none, and the column holds the whole uint32
-- range of the command. It is the console's own business: no application and
-- no view of plugin_api_v1 reads it, and tenant.limits_changed enters only the
-- platform journal, whose publication list leaves it out.
ALTER TABLE tenants
    ADD COLUMN max_active_members bigint NOT NULL DEFAULT 0,
    ADD CONSTRAINT tenants_max_active_members_check CHECK (max_active_members BETWEEN 0 AND 4294967295);

-- An account counts while it is neither suspended nor deleted. The trigger
-- refuses every write that makes one more account count beyond the limit, on
-- every path: console, contacts, platform, provisioning API and lifecycle.
-- Under a limit it takes the tenant owners lock, which lockTenantOwners also
-- takes first, so two writers cannot both fill the last seat, and counts
-- after it with a fresh snapshot. It runs after protect_deleted_resource, by
-- name, so a write to a deleted resource still fails as such. A limit set below
-- the current count blocks growth only. A limit lowered concurrently applies
-- from its commit on. Without a limit the trigger locks nothing, so a first
-- limit does not wait for a member write in flight, which may hold one seat
-- beyond it: locking every member write of every tenant would cost more.
CREATE FUNCTION enforce_member_limit() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE
    maximum bigint;
    active bigint;
BEGIN
    IF NEW.disabled_at IS NOT NULL OR NEW.deleted_at IS NOT NULL THEN
        RETURN NEW;
    END IF;
    IF TG_OP = 'UPDATE' AND OLD.disabled_at IS NULL AND OLD.deleted_at IS NULL THEN
        RETURN NEW;
    END IF;
    -- An upsert fires BEFORE INSERT for a row that exists: the conflict turns it
    -- into an update, whose own trigger decides.
    IF TG_OP = 'INSERT' AND EXISTS (SELECT 1 FROM public.users WHERE id = NEW.id) THEN
        RETURN NEW;
    END IF;
    SELECT max_active_members INTO maximum FROM public.tenants WHERE id = NEW.tenant_id;
    IF maximum IS NULL OR maximum = 0 THEN
        RETURN NEW;
    END IF;
    PERFORM pg_advisory_xact_lock(hashtextextended('tenant-owners:' || NEW.tenant_id::text, 0));
    SELECT max_active_members INTO maximum FROM public.tenants WHERE id = NEW.tenant_id;
    IF maximum = 0 THEN
        RETURN NEW;
    END IF;
    SELECT count(*) INTO active FROM public.users
    WHERE tenant_id = NEW.tenant_id AND id <> NEW.id AND disabled_at IS NULL AND deleted_at IS NULL;
    IF active >= maximum THEN
        RAISE EXCEPTION 'tenant member limit reached' USING ERRCODE = 'P7540';
    END IF;
    RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION enforce_member_limit() FROM PUBLIC;
CREATE TRIGGER users_member_limit BEFORE INSERT OR UPDATE OF disabled_at, deleted_at ON users
    FOR EACH ROW EXECUTE FUNCTION enforce_member_limit();
