-- Drops only sync bookkeeping: the next member event of each application is
-- read back once and compared with the desired representation.
DROP TABLE app_member_sync;
