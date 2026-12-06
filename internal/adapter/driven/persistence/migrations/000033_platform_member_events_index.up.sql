-- The Team page journal reads the latest team events among every platform
-- record: without this index, few of them means a walk of the whole history.
-- It has a migration of its own: 000032 locks access_email_outbox, which a
-- contact update writes after platform_events, so building the index in the
-- same transaction would take the two tables in the opposite order.
CREATE INDEX platform_events_member_idx
    ON platform_events (occurred_at DESC, id DESC) WHERE subject_type = 'platform_member';
