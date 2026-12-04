-- The roles each plugin permission is granted to. A row grants a role
-- definition, not a person: who holds the role stays scoped to a tenant or
-- an organization. The plugin host adds the default roles of a manifest
-- whenever it loads the plugin, and the HTTP adapter reads the rows on every
-- plugin request, counting those the serving process still declares.
CREATE TABLE plugin_role_grants (
    plugin_name text NOT NULL CHECK (plugin_name ~ '^[a-z][a-z0-9-]{0,62}$'),
    permission  text NOT NULL CHECK (starts_with(permission, plugin_name || '.') AND substr(permission, length(plugin_name) + 2) ~ '^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$'),
    role        text NOT NULL CHECK (role IN ('tenant:owner', 'tenant:member', 'organization:owner', 'organization:admin', 'organization:member', 'admin:platform')),
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (plugin_name, permission, role)
);

REVOKE ALL ON plugin_role_grants FROM PUBLIC;
GRANT SELECT, INSERT ON plugin_role_grants TO console_app;
