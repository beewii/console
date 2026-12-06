-- Platform access notices are lost: they are addressed to no tenant account.
DELETE FROM access_email_outbox WHERE message_type = 'platform_access.send.v1';
DROP INDEX platform_events_member_idx;
DROP INDEX access_email_outbox_principal_idx;
ALTER TABLE access_email_outbox DROP CONSTRAINT access_email_outbox_shape_check;
ALTER TABLE access_email_outbox DROP CONSTRAINT access_email_outbox_message_type_check;
ALTER TABLE access_email_outbox ADD CONSTRAINT access_email_outbox_message_type_check
    CHECK (message_type IN ('access_email.send.v1', 'tenant_notice.send.v1'));
ALTER TABLE access_email_outbox
    DROP COLUMN principal_id,
    ALTER COLUMN tenant_id SET NOT NULL,
    ALTER COLUMN user_id SET NOT NULL;
