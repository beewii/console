-- The grants are the default roles of the plugin manifests, which the
-- plugin host writes again on the next load: dropping them loses nothing.
DROP TABLE plugin_role_grants;
