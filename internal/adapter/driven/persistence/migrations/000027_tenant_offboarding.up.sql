-- A standalone administrator offboards a tenant from the browser. console_app can
-- schedule and cancel the deletion of a tenant, under one fixed URI, through the two
-- functions below. It still cannot confirm an export or purge: those two steps are what
-- make a deletion irreversible, and they stay with console_provisioner and the worker.
CREATE FUNCTION platform_schedule_tenant_deletion(scope uuid, request text, retention_seconds bigint) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(1935761755,2);
    IF EXISTS(SELECT 1 FROM public.resource_deletions WHERE resource_type='tenant' AND tenant_id=scope AND resource_id=scope) THEN
        RETURN false;
    END IF;
    PERFORM public.schedule_resource_deletion('tenant', scope, scope, 'urn:console:actor:platform',
        COALESCE(NULLIF(request, ''), replace(gen_random_uuid()::text, '-', '')), retention_seconds);
    RETURN true;
END $$;
REVOKE ALL ON FUNCTION platform_schedule_tenant_deletion(uuid, text, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION platform_schedule_tenant_deletion(uuid, text, bigint) TO console_app;

-- Cancelling gives the tenant back suspended, whatever it was before: reactivating it
-- stays a separate act. A confirmed export goes with the deletion, and the new
-- updated_at keeps an older export from confirming a later deletion. tenant.updated
-- makes applications read the tenant again, so the wire contract gains no event type.
CREATE FUNCTION platform_cancel_tenant_deletion(scope uuid, request text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(1935761755,2);
    PERFORM set_config('app.tenant_id', scope::text, true);
    DELETE FROM public.resource_deletions WHERE resource_type='tenant' AND tenant_id=scope AND resource_id=scope;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    UPDATE public.tenants SET deleted_at=NULL, updated_at=clock_timestamp() WHERE id=scope;
    INSERT INTO public.tenancy_events (tenant_id, actor_uri, request_id, action, subject_type, subject_id)
    VALUES (scope, 'urn:console:actor:platform', COALESCE(NULLIF(request, ''), replace(gen_random_uuid()::text, '-', '')), 'tenant.updated', 'tenant', scope::text);
    RETURN true;
END $$;
REVOKE ALL ON FUNCTION platform_cancel_tenant_deletion(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION platform_cancel_tenant_deletion(uuid, text) TO console_app;

-- What the administrator shell shows about a pending deletion. console_app has no grant
-- on resource_deletions. No row means no deletion is scheduled.
CREATE FUNCTION tenant_deletion_state(scope uuid)
RETURNS TABLE(deleted_at timestamptz, purge_after timestamptz, confirmed_at timestamptz, export_sha256 text, awaits_applications boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog AS $$
    SELECT d.deleted_at, d.purge_after, d.confirmed_at, d.export_sha256, public.purge_awaits_app_sync('tenant', scope, scope)
    FROM public.resource_deletions d
    WHERE d.resource_type='tenant' AND d.tenant_id=scope AND d.resource_id=scope
$$;
REVOKE ALL ON FUNCTION tenant_deletion_state(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION tenant_deletion_state(uuid) TO console_app;

-- A purge receipt names the tenant's generated reference, so it can be matched with a
-- contract once the record is gone. The reference is opaque, stays out of publication,
-- and leaves with the receipt at the end of audit retention.
ALTER TABLE resource_purge_events ADD COLUMN reference text;

-- As in 000016, with the reference read before the record goes.
CREATE OR REPLACE FUNCTION purge_resource(kind text, scope uuid, target uuid) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE job public.resource_deletions; key jsonb; removed_max bigint; previous_scope text:=current_setting('app.tenant_id',true); tenant_reference text;
BEGIN
    PERFORM pg_advisory_xact_lock(1935761755,2);
    PERFORM set_config('app.tenant_id',scope::text,true);
    SELECT * INTO job FROM public.resource_deletions WHERE resource_type=kind AND tenant_id=scope AND resource_id=target FOR UPDATE;
    IF NOT FOUND OR job.confirmed_at IS NULL OR job.purge_after>clock_timestamp() THEN RETURN false; END IF;
    -- A pending parent owns its entire frozen subtree and its export receipt.
    IF kind<>'tenant' AND EXISTS(SELECT 1 FROM public.tenants WHERE id=scope AND deleted_at IS NOT NULL) THEN RETURN false; END IF;
    PERFORM pg_advisory_xact_lock_shared(1935761755,1);
    PERFORM public.purge_product_resources(kind,scope,target);
    -- Fence enqueue while removing both publication and materialized deliveries.
    PERFORM 1 FROM public.change_publication_state WHERE singleton FOR UPDATE;
    key:=jsonb_build_object('tenant_id',scope);
    IF kind='organization' THEN key:=key||jsonb_build_object('organization_id',target);
    ELSIF kind='member' THEN key:=key||jsonb_build_object('member_id',target); END IF;
    SELECT max(sequence) INTO removed_max FROM public.change_publication WHERE resource_key @> key;
    UPDATE public.webhook_subscriptions SET history_lost_at=clock_timestamp() WHERE last_sequence<removed_max;
    DELETE FROM public.webhook_deliveries WHERE (convert_from(body,'UTF8')::jsonb->'data'->'key') @> key;
    DELETE FROM public.change_publication WHERE resource_key @> key;
    DELETE FROM public.resource_purge_events WHERE resource_key @> key;
    IF kind='tenant' THEN
        SELECT p.reference INTO tenant_reference FROM public.tenant_profiles p WHERE p.tenant_id=scope;
        DELETE FROM public.sessions WHERE hostname IN (SELECT hostname FROM public.tenant_domains WHERE tenant_id=scope);
        DELETE FROM public.session_handoffs WHERE active_tenant_id=scope OR target_hostname IN (SELECT hostname FROM public.tenant_domains WHERE tenant_id=scope);
        DELETE FROM public.auth_requests WHERE target_tenant_id=scope OR target_hostname IN (SELECT hostname FROM public.tenant_domains WHERE tenant_id=scope);
        UPDATE public.sessions SET active_tenant_id=NULL WHERE active_tenant_id=scope;
        DELETE FROM public.tenancy_events WHERE tenant_id=scope;
        DELETE FROM public.platform_events WHERE (subject_type='tenant' AND subject_id=scope::text)
            OR (subject_type='tenant_domain' AND split_part(subject_id,':',1)=scope::text);
        DELETE FROM public.organization_memberships WHERE tenant_id=scope;
        DELETE FROM public.users WHERE tenant_id=scope;
        DELETE FROM public.organizations WHERE tenant_id=scope;
        DELETE FROM public.tenant_domains WHERE tenant_id=scope;
        DELETE FROM public.tenants WHERE id=scope;
        DELETE FROM public.resource_deletions WHERE tenant_id=scope;
    ELSIF kind='organization' THEN
        DELETE FROM public.tenancy_events WHERE tenant_id=scope AND ((subject_type='organization' AND subject_id=target::text)
            OR (subject_type='organization_membership' AND split_part(subject_id,':',1)=target::text) OR resource_key @> key);
        DELETE FROM public.organization_memberships WHERE tenant_id=scope AND organization_id=target;
        DELETE FROM public.organizations WHERE tenant_id=scope AND id=target;
    ELSIF kind='member' THEN
        UPDATE public.tenancy_events SET actor_user_id=NULL,actor_uri='urn:console:actor:erased' WHERE tenant_id=scope AND actor_user_id=target;
        DELETE FROM public.tenancy_events WHERE tenant_id=scope AND ((subject_type='account' AND subject_id=target::text)
            OR (subject_type='organization_membership' AND split_part(subject_id,':',2)=target::text) OR resource_key @> key);
        DELETE FROM public.organization_memberships WHERE tenant_id=scope AND user_id=target;
        DELETE FROM public.users WHERE tenant_id=scope AND id=target;
    END IF;
    DELETE FROM public.resource_deletions WHERE resource_type=kind AND tenant_id=scope AND resource_id=target;
    INSERT INTO public.resource_purge_events(tenant_id,resource_type,resource_key,etag,export_sha256,reference)
        VALUES(scope,kind,key,'W/"u-'||(extract(epoch FROM job.deleted_at)*1000000)::bigint::text||'"',job.export_sha256,tenant_reference);
    PERFORM set_config('app.tenant_id',COALESCE(previous_scope,''),true);
    RETURN true;
END $$;
REVOKE ALL ON FUNCTION purge_resource(text,uuid,uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION purge_resource(text,uuid,uuid) TO console_webhook;

-- The end-of-contract export returns what the purge destroys, under tenant row security,
-- and the operator reads the receipts through the same role.
GRANT SELECT ON tenant_profiles, tenant_contacts, resource_purge_events TO console_provisioner;
