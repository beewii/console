-- A binary of this version reads and writes the column removed below, so stop the
-- servers before rolling back. Tenant limits are lost.
DROP TRIGGER users_member_limit ON users;
DROP FUNCTION enforce_member_limit();
ALTER TABLE tenants DROP COLUMN max_active_members;
