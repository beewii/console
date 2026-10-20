-- Drops only observation bookkeeping; the next worker start captures a fresh
-- cursor and observes again from the current end of each feed.
DROP TABLE app_tenant_observation;
DROP TABLE app_event_cursors;
