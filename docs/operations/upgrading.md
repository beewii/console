# Upgrading

Every release embeds its migrations. To upgrade:

1. Read the release notes of every version between the deployed one and the
   target, and apply what they ask before starting.
2. Back up the database.
3. Apply migrations with the owner URL, `console migrate up`, or let `serve`
   apply them when `CONSOLE_DATABASE_AUTO_MIGRATE=true`. In production, run them
   separately and keep owner credentials out of runtime processes; see
   [Deployment](deployment.md).
4. Replace every `serve` and `worker` process with the new version.
5. Check anonymously that the source link on the sign-in page serves the
   source of the deployed revision.

Prefer a forward fix to a rollback once production writes happened.
`console migrate down` reverts one migration at a time, and some down
migrations discard data: the pages that describe a feature say which.

## Platform roles by source

Migration 000031 copies every `admin:platform` principal as an identity
provider grant and replaces `CONSOLE_DEV_PLATFORM_ADMIN_EMAIL`, which now fails
validation when it carries a value, with `CONSOLE_PLATFORM_ADMIN_EMAILS`. Set
the same list on every replica.

A replica of the previous release writes only `principals.platform_role`,
which upgraded replicas never read. A sign-in it serves after the migration
can therefore revoke an administrator in that column while the copied grant
keeps them administrator everywhere else. Upgrade with an explicit cutover:

1. Stop sending sign-in callbacks (`/oidc/callback`, `/oauth/github/callback`,
   `/oidc/google/callback`) to replicas of the previous release, or stop them,
   and let in-flight sign-ins finish. Sessions already open keep working.
2. Apply the migrations.
3. Start the upgraded replicas and send callbacks to them only. Replace the
   remaining replicas of the previous release before sending them callbacks
   again.
4. Grant `operator:platform` only once every replica is upgraded: a replica
   of the previous release sees an operator as no role.

The down migration keeps every administrator as `principals.platform_role` and
loses the sources and every operator role.

## Platform access notice

Migration 000032 lets an `access_email_outbox` row address a principal instead
of a tenant account, for the notice the Team page queues. A `worker` of an
earlier release cannot read such a row: its claim fails and rolls back, so the
row stays first in the queue, and the worker takes it again on every poll and
logs the failure. From then on that worker sends no access email at all, tenant
mail included, until it is replaced. Replace every `worker` before anyone adds a
member on the Team page. The down migration deletes the platform
access notices and keeps every tenant message.

Migration 000033 indexes the team journal among the platform events. Writes to
`platform_events`, such as a tenant change, wait while it builds.

## Custom platform roles

Migration 000034 adds `access_roles` and `access_role_permissions`, and lets a
console grant hold a custom role instead of a built-in one, its `builtin_role`
then NULL. A replica of an earlier release cannot read such a grant: the
session and sign-in of its holder fail there. Upgrade every replica before
anyone assigns a custom role on the Team page; creating roles and setting their
permissions is safe earlier. The down migration refuses while a custom role
exists: give its holders another role and delete it on the Roles page first.
Like every refusing down migration, it leaves the migration version marked
dirty (`console migrate version` reports it). Once the roles are deleted, mark
version 34 clean again, then retry:

```sql
UPDATE schema_migrations SET version = 34, dirty = false;
```

## Dropping the legacy platform role

Migration 000035 drops `principals.platform_role`: `platform_role_assignments`
becomes the only store of platform roles, and the orphan purge keeps a
principal only for its accounts and assignments. A principal that only its
copy protected, which only a replica older than 000031 could leave behind, is
purged once it ages. Upgrade from a release that has migration 000034, on
every replica. A replica of that release still writes the column at sign-in,
at startup and on Team page changes, and those acts fail once it is gone,
without granting anything. Upgrade with an explicit cutover:

1. Stop sending sign-in callbacks and Team page changes to replicas of the
   previous release, or stop them, and let in-flight requests finish.
2. Apply the migrations.
3. Start the upgraded replicas only.

To roll back, stop the writers, run `console migrate down` with the release
that has migration 000035, then start the release that has migration 000034.
That one step leaves the schema at 000034: a release before it needs the
down migrations of the sections above, in reverse order, before it starts.
The down migration restores the column as `admin:platform` for every
principal any source makes an administrator, NULL otherwise, and keeps every
assignment, operators and custom roles included.

## Plugin database roles

Migration 000037 serves the [read views of plugins](../development/plugins.md#data)
and aborts until the `NOLOGIN NOBYPASSRLS` non-superuser groups
`console_plugin` and `console_plugin_platform` exist. Create them before
applying it, as [Deployment](deployment.md#plugin-roles) shows, then provision
each plugin that keeps data. A plugin variable `DATABASE_URL` must now name the
plugin's own role, `console_plugin_<name>`: every command refuses any other.
The down migration drops the views, keeps the groups, the plugin roles and
their schemas, and stops if a plugin object depends on a view.

## Source URL requirement

`CONSOLE_SOURCE_URL` is required outside development. Every command that loads
the configuration (`serve`, `worker`, `migrate` and the others) fails
validation without it. Set it to the public https location of the source code
of the deployed build, including your own changes: every page links to it, as
AGPLv3 section 13 requires.
