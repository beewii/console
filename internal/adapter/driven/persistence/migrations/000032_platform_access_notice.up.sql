-- The platform access notice tells a person that the team gave them a console
-- grant. It is addressed to a principal, not to a tenant account: its row
-- carries principal_id only, and the tenant messages keep tenant_id and
-- user_id only. The recipient is still resolved at claim time.
ALTER TABLE access_email_outbox
    ADD COLUMN principal_id uuid REFERENCES principals (id) ON DELETE CASCADE,
    ALTER COLUMN tenant_id DROP NOT NULL,
    ALTER COLUMN user_id DROP NOT NULL;

ALTER TABLE access_email_outbox DROP CONSTRAINT access_email_outbox_message_type_check;
ALTER TABLE access_email_outbox ADD CONSTRAINT access_email_outbox_message_type_check
    CHECK (message_type IN ('access_email.send.v1', 'tenant_notice.send.v1', 'platform_access.send.v1'));
ALTER TABLE access_email_outbox ADD CONSTRAINT access_email_outbox_shape_check CHECK (
    CASE message_type
        WHEN 'platform_access.send.v1' THEN principal_id IS NOT NULL AND tenant_id IS NULL AND user_id IS NULL
        ELSE principal_id IS NULL AND tenant_id IS NOT NULL AND user_id IS NOT NULL
    END
);

-- One notice per principal, which a new first console grant queues again.
CREATE UNIQUE INDEX access_email_outbox_principal_idx
    ON access_email_outbox (message_type, principal_id) WHERE principal_id IS NOT NULL;

-- The Team page journal reads the latest team events among every platform
-- record: without this index, few of them means a walk of the whole history.
CREATE INDEX platform_events_member_idx
    ON platform_events (occurred_at DESC, id DESC) WHERE subject_type = 'platform_member';
