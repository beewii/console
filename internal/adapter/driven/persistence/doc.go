// Package persistence is the driven adapter for PostgreSQL connectivity
// (pgxpool) and embedded, versioned SQL migrations. It implements the auth,
// tenancy, platform, and access-email stores. Every tenant-scoped operation runs in a transaction
// with a transaction-local app.tenant_id setting so PostgreSQL row security
// remains active for reads as well as writes and cannot leak through the pool.
// Query paths use withTenantReadOnly so PostgreSQL rejects an accidental write.
// Principals, identities, browser flows, sessions, platform events, and the
// operational outbox are global. The data-plane role owns the outbox delivery
// lifecycle, including retention deletion. Narrow SECURITY DEFINER functions
// resolve only the active tenant accounts of one principal and never
// organization data.
// platform_role_assignments keeps one platform role per principal and source:
// a built-in role, or for a console grant only a custom role of access_roles,
// which restricts its deletion. The session reads the role references and, as
// JSON, the explicit permissions of each custom role on every request.
// ResolvePrincipal rewrites the config and idp rows of the signing-in
// principal; SyncConfiguredAdmins, run by serve before it listens under an
// advisory lock, the config rows of the configured list. Both audit real
// changes only as platform_member.* events. platform_role_assignments is the
// only store of platform roles: migration 000035 dropped the
// principals.platform_role copy older replicas read. fold_pending_principal,
// owned by the owner and reading accounts past forced row security, merges a
// pending principal into the identity that now carries its verified address,
// audited as platform_member.folded. Every writer of an assignment locks the
// principal first and stamps principals.updated_at with the database clock;
// delete_orphan_principals locks its candidates with SKIP LOCKED and checks
// them again in a second statement, so a principal granted while the purge
// runs is never deleted on a stale snapshot. A sign-in refused because
// another principal keeps the address still commits its idp grant, and a
// deadlock victim, at sign-in or at startup, is tried again once.
// The console rows are the platform team's: AddMember, ChangeMemberRole and
// RevokeMember each take the platform-team advisory lock first, then write the
// grant, its platform_member audit record and, for a first console grant, the
// platform access notice in one transaction. Under that lock they check that
// the actor, share-locked, still holds every role of the request, recheck the
// stored role against the roles the actor may touch, keep config and idp rows
// read-only, and refuse to take the last admin:platform of any source,
// share-locking the grant they rely on against a concurrent sign-in. A custom
// role of the actor must still grant every permission the request read in it,
// and the role a grant gets or loses must keep the version the guard checked.
// CreateRole, UpdateRole, DeleteRole and SetRolePermission take the same lock,
// lock the role row, require the version the caller checked and bump it on a
// real change, recording platform_role.* events by role ID, or role ID and
// permission key, only then. The down migration of 000034 locks
// platform_role_assignments and access_roles, in that order, before it refuses
// while a custom role exists. AuditEvents reads platform_events across every
// subject for the audit page, filtered in SQL and paged by offset in the
// order of platform_events_occurred_at_idx, and joins the current address of
// the actor and the current name of the subject: a tenant, a custom role or a
// member. A subject ID is cast to a UUID only once it has the shape of one.
// AuditActors reads the principals the journal names as actors, a DISTINCT
// over the whole journal that every audit page view, and every export filtered
// by actor, pays; an index would come in its own numbered migration once a
// query plan shows the need. Neither
// writes: platform_events stays append-only. TeamEvents and TenantEvents keep
// their own narrower reads. An act
// aborted as a deadlock with startup or a fold runs again once, as they do. Sign-in
// and startup do not take that lock: their sources stay authoritative. The
// outbox addresses a tenant account or, for the platform notice, a principal.
// A principal has one notice row, live (pending or processing) only while it
// holds a console grant: RevokeMember withdraws it as grant_revoked, and each
// grant starts it again under a new id, hence a new Message-ID, so that a
// worker holding the old id can neither complete nor reschedule it. Claim
// reads the address outside tenant row security, only while the row is still
// processing under that id and the console grant exists. A fold deletes a
// pending principal and with it its notice, so fold_pending_principal first
// moves the notice of the pending principal's console grant to the survivor,
// whatever its status, id and lease included, since the sign-in that folds
// may still be refused on a tenant host without an account; Claim reads the
// row's current principal for the same reason.
// Owner-changing mutations first take a transaction-scoped advisory lock keyed
// by tenant or organization, before reading or locking individual owners.
// Provisioning and console writes share these locks across connections and
// replicas. Read-committed write transactions re-read counts after the lock;
// bootstrap remains allowed, and inactive owners do not count. Organization
// owners count membership state independently of account or ancestor status.
// Tenancy console mutations then check the last-owner invariant, apply
// the change, and append the audit record in one transaction, so an applied
// change can never lack its record and the invariant cannot lose a race.
// Standalone platform tenant creation similarly commits the tenant, optional
// domain, first owner account, Home organization and owner membership, access
// email, and both global and tenant audit records as one unit. The owner
// account is linked immediately only when its email matches the platform
// actor's verified principal email. A platform plugin's tenancy command
// writes the same rows under its actor URI, urn:console:actor:plugin:<name>,
// with no principal: platform_events.actor_uri (migration 000038) for the
// platform audit, and record_plugin_tenancy_event,
// plugin_schedule_tenant_deletion and plugin_cancel_tenant_deletion, which
// build the URI from a validated plugin name, for the tenant journal.
// cancel_resource_deletion is the counterpart of schedule_resource_deletion,
// for tenants only. SetTenantLimits stores tenants.max_active_members
// (migration 000039) without touching updated_at, and records
// tenant.limits_changed in the platform audit, which publishes nothing. The
// users_member_limit trigger refuses, with SQLSTATE P7540 that lifecycleError
// maps to ErrMemberLimit, any write that makes an account active beyond the
// limit, on every path; under a limit it takes the tenant owners advisory lock
// before counting, and its transaction must read committed data, as withTenant
// and withTenantContext ensure. A path that locks a user row and then creates
// or reactivates another account takes lockTenantOwners first, so the trigger's
// lock never comes after a row lock another writer waits on. Without a limit
// the trigger locks nothing, so SetTenantLimits takes the lifecycle lock
// exclusively and a first limit waits for the member writes in flight. The
// tenant export maps a plugin URI to urn:console:actor:platform: it goes to the
// customer, to whom a platform plugin stays invisible. Managed ensure operations remain
// independent and never bootstrap implicit organization access. Rejected owner
// transitions roll back all fields and timestamps and append no audit event.
//
// Migration 000009 journals every effective provisioning PUT with an explicit
// URI actor and request ID. Each upsert takes its scope lock (tenant owners,
// domain, organization owners, team or team membership), then locks its row,
// then compares the declared fields of the version it replaces, read in a CTE,
// with those it returns, independent of timestamp collisions; PostgreSQL 17 has
// no OLD/NEW in RETURNING. Without the scope lock, two concurrent first writes
// both find no row and both report a creation. A key hidden by row security in
// another tenant gets a plain insert, whose unique violation is a conflict.
// Restricted triggers assign a
// shared sequence and publish identifier-only facts from both audit journals.
// The data plane cannot read or write global publication; the provisioner can
// read it and refresh its safe horizon, but cannot insert into it directly.
// refresh_change_horizon runs in a short read-committed transaction and uses a
// nonblocking exclusive advisory lock against shared writer locks. Readers must
// bound publication queries by that horizon.
// Operator-only prune_change_history removes expired audit and a settled
// publication prefix; its retained floor bounds event cursors, even when empty.
// Rolling back 000009 discards URI audit and all publication.
// ChangeStore refreshes the horizon in a separate committed transaction, then
// reads the floor, horizon and rows in one read-only repeatable-read snapshot.
// AppSyncStore reads whole-tenant snapshots, teams included, under the
// tenant's RLS context in one repeatable-read, read-only transaction, reduces
// change pages to touched tenants, and keeps per-application cursors and
// per-tenant outcomes in the RLS-free bookkeeping tables of migration 000018,
// which hold identifiers, times and codes only. The provisioner role writes
// them; the application role only reads outcomes. An outcome for a tenant
// purged meanwhile is dropped, and a purge removes a tenant's outcomes.
// BeginTenant inserts the tenant's row under the shared lifecycle lock before
// the snapshot and any remote write, and returns the hostnames already sent;
// AddHostname appends the one about to be sent. A trigger records in
// tenant_domain_history every tenant that has ever had a console hostname,
// whatever the syncs saw, and the snapshot reads it. AcquireApp holds a
// session advisory lock keyed by hashtextextended('appsync:' || app_id) on a
// dedicated connection outside the pool, so a standby worker waits without
// consuming the pool: one extra connection per worker and declared
// application.
// ApplyEvents records a page's observations and moves the event cursor of
// migration 000019 in one transaction, with database times so that drift
// compares with snapshot times; observations of tenants the console does not
// have are dropped. RecordTenant stamps completed_at with the database time of
// a successful outcome, after the sync's last write; readiness compares the
// horizon with it. A page that caught up moves observed_until, the horizon,
// to the database time taken before its request, never back; RestartEvents
// stamps restarted_at, before which no sync counts as observed.
// Migration 000023 adds the tenant record and removes the blind owner correction
// of migration 000022. tenant_profiles is separate from
// tenants so that editing it leaves tenants.updated_at, the source of the
// application ETag, alone; it is under forced row security, and console_app has no
// write grant on its generated reference. A trigger gives every new tenant a row,
// whichever path created it. tenant_follow_up scopes itself to one tenant to read
// the reference, the owner state and the best email state among active owners, and
// restores the caller's scope. record_platform_tenancy_event writes the tenant
// journal under the fixed urn:console:actor:platform, the only URI console_app can
// write, for a closed list of acts and only inside the same tenant's scope.
// tenant.record_updated is never published. A rename is published once, by its
// tenant journal row, and platform_events publishes a positive list of actions.
// Migration 000024 adds tenant_contacts under forced row security, removed by cascade
// with its account, so purges need no change. A designation is journaled on its
// account, which a member purge erases, and stays out of publication. Reading contacts
// in the platform shell writes its audit record in the same transaction. Changing an
// address goes through updateAccountIdentity, which detaches the account and clears
// its sign-in dates. stampAccountSignIn writes those dates on the account of the tenant
// a session enters, never on the person's other accounts. The outbox also carries
// tenant_notice.send.v1, for active owners who have signed in; Claim drops one whose
// recipient is no longer such an owner.
// Migration 000025 lets the owner read and update users with no tenant in scope,
// which list_active_principal_tenants, resolve_active_principal_account,
// attach_principal_accounts and delete_orphan_principals need under an owner that is
// neither a superuser nor BYPASSRLS. No other function needs it: each filters by tenant
// and sets its own scope. A superuser hides this class of defect, so the
// TestRestrictedOwner tests run against postgres-test-restricted.
// Migration 000026 adds adoption counts to tenant_follow_up, which still scopes itself
// to one tenant. Accounts and organizations pending deletion count nowhere.
// Migration 000027 gives console_app platform_schedule_tenant_deletion and
// platform_cancel_tenant_deletion, which fix the actor URI, and tenant_deletion_state to
// read a deletion without any grant on resource_deletions. Confirming and purging stay
// out of its reach: those make a deletion irreversible. Cancelling moves updated_at, so
// an export taken before it cannot confirm a later deletion. purge_resource now keeps a
// tenant's generated reference in resource_purge_events, which publication leaves out.
// console_provisioner reads tenant_profiles and tenant_contacts for ExportTenant, under
// tenant row security, and resource_purge_events for PurgeReceipts.
// The member ETags of migration 000021 (app_member_sync) are RLS-free sync
// bookkeeping too, holding identifiers and opaque versions only; a foreign key
// to users drops them with a purged member, and SaveMemberETag records nothing
// for a member the console does not have. Member reads the desired member
// under the tenant's RLS context. users.locale (migration 000020) carries the
// draft.3 tag check, and resolve_active_principal_account returns it for the
// session. SetAccountLocale writes it with one account.updated record, as the
// person or as an application URI, and nothing on the same value.
// ObservationProgress reads both, and the application role may read them
// without the opaque cursor. Like 000018, these tables hold identifiers, times
// and event types only and carry no row-level security.
// A snapshot's ReadAt is read under the shared lifecycle lock before the
// snapshot itself, so every deletion stamped earlier is in it. The purge hook
// of migration 000018 raises P7520 while an application holding the tenant has
// no successful sync newer than the deletion. pending_resource_purges leaves
// such deletions out of the batch so they cannot starve ready ones, and
// PurgeDue reports their count from deferred_resource_purges. The 000018 down
// migration refuses while one is waiting. RecordedAppIDs lets the worker warn
// about undeclared applications whose rows hold purges back.
// Migration 000010 persists the feed UUID shared by replicas; rolling it back
// and reapplying changes the source without deleting publication rows.
// Conditional Ensure writes check the existing row timestamp under FOR UPDATE
// after scope locks and before owner guards, upserts and journal writes. Missing
// or stale resources fail without mutation; nil conditions remain unconditional.
// Without an explicit identity, EnsureUser clears principal_id when email changes, in the
// same upsert and transaction as the representation and audit fact. Row locking
// serializes this detachment with sign-in attachment. Existing sessions and
// handoffs cannot authorize the detached account because account resolution
// reads its current principal_id; other accounts and global sessions survive.
// Migration 000011 adds subscriptions and one pending delivery per subscription.
// The dedicated console_webhook role reads publication and signing secrets but
// cannot read account/session data. Enqueue copies immutable CloudEvents bytes
// and advances a subscription checkpoint atomically, locking the retention
// state against pruning. Claims use SKIP LOCKED; lease UUIDs and configuration
// generations fence acknowledgements. The restricted maintenance function runs
// journal, orphan-principal and terminal-delivery retention under its owner.
// Subscription public timestamps exclude secret rotation. Rollback drops the
// webhook queue and secrets, preserving publication and feed identity.
// Migration 000012 stores the declared identity on users, permits NULL verified
// principal emails and enforces one account per principal per tenant. Only the
// provisioner can execute provision_identity; it cannot directly write global
// identities. That function locks the principal before account row locks, as
// sign-in does. Failed conditions and conflicts roll back even newly created
// principals. Email attachment skips explicit identities and already occupied
// tenant links. Identity removal detaches; retaining it preserves the principal
// across contact email changes. Rollback refuses email-less principals and then
// drops declaration metadata while preserving existing principal links.
//
// Migrations live in internal/adapter/driven/persistence/migrations as
// numbered up/down pairs and ship inside the binary; they are the only way the
// schema changes. Migration 000008 preserves account updated_at during identity
// attachment and adds a persistent cursor key readable only by the provisioner
// (and migration owner), plus bytewise hostname pagination indexing. Replicas
// sharing a database share the key. Rolling back 000008 invalidates its cursors.
// ProvisioningReadStore uses typed, paginated queries separate from console
// authorization. Scoped lists check their parent under RLS; each result reads
// its representation and timestamp together, including suspended resources.
// Sign-ins and local no-op writes preserve representation timestamps.
// Rolling back defaults to a single step; a full rollback
// requires the explicit down-all action because it may destroy data.
//
// This adapter may implement ports owned by a core context. Core packages must
// never import persistence or its PostgreSQL types.
// Migration 000013 adds hashed logout replay keys and a principal logout time.
// Revocation locks the principal and commits the guard, session/handoff deletion
// and time together. Handoff creation rejects older authentication starts;
// completion locks that same principal before atomically consuming and rotating.
// Both workers purge expired guards through a restricted database-time function.
// Rollback removes only replay guards and logout times. Legacy pre-000006 SQL
// and direct session seeding are test helpers, absent from the production binary.
// Migration 000014 adds optional identifier key/version metadata to tenant audit
// rows. RecordResourceEvent accepts context-neutral adapter values in the caller's
// transaction; built-in console/provisioning writers use it too. Product facts
// share sequence, horizon, feed, webhooks and retention. RLS and actor-column
// grants remain enforced; explicit metadata cannot override built-in resources.
// Rollback preserves audit text and publication but removes audit key/version
// metadata. Stop product writers before restoring the built-in-only publisher.
// Migration 000015 grants the provisioner DELETE on domains and memberships
// only. Deletion locks the hostname or organization owner set, checks conditions
// and journals the old version before removal in the same transaction. Rollback
// revokes grants; it cannot restore deleted rows. Export reads seven built-in
// families in one read-only repeatable-read snapshot under tenant RLS, omitting
// principal IDs and secrets; ExportTenant does the same for one tenant and adds what
// its purge destroys. Operator-only DetachWebhooks checks a recorded
// platform administrator and removes subscriptions/deliveries atomically;
// resources, identities, sessions, audit and publication survive.
// Migration 000016 adds irreversible scheduled deletion and an export receipt
// gate. Normal mutations acquire a shared lifecycle barrier before row locks;
// schedule/purge use its exclusive counterpart. Deleted roots freeze descendants.
// Purge uses narrowly granted owner functions under explicit RLS context and
// commits product cleanup, dependent deletion, actor sanitization, publication
// removal and a global terminal fact atomically. Failed hooks/FKs roll back.
// Parent table DELETE is never granted to a runtime role. Rollback refuses
// pending deletions and cannot restore purged data.
// Migration 000017 adds forced-RLS teams and team memberships. Team UUIDs are
// instance-unique; memberships reference the organization membership, which a
// purge or deletion removes by cascade. TeamStore publishes keyed team facts,
// deletes only empty teams, and DeleteMembership revokes the member's team
// memberships with explicit facts first. Rollback refuses while teams exist.
// Migration 000028 adds plugin_configs and plugin_secrets under forced RLS,
// granted to the application role only, cascading from tenants and frozen
// while the tenant is pending deletion; its rollback refuses while rows
// remain. PluginSettingsStore seals secrets with AES-256-GCM, the nonce
// prefixed, and the additional data tenant|plugin|key; it records no audit
// fact, since plugin settings are not tenancy facts.
// Migration 000029 adds plugin_instance_configs and plugin_instance_secrets,
// the settings a plugin shares across tenants, without tenant or RLS, granted
// to the application role only; its rollback refuses while rows remain. The
// Instance methods of PluginSettingsStore seal with the additional data
// instance|plugin|key, which no tenant secret shares.
// Migration 000030 adds plugin_role_grants, the role definitions, such as
// tenant:owner, each plugin permission is granted to, without tenant or RLS,
// granted to the application role for reads and inserts only.
// PluginRoleGrants.Seed adds the manifest defaults of a plugin and removes
// nothing, so replicas on different manifests never undo each other; the
// rollback drops the rows, since the next load writes them again.
// Migration 000036 adds plugin_offers and plugin_offer_tenants, the offer of
// each tenant plugin, without tenant or RLS and read-only to the application
// role, plugin_activations and plugin_activation_events under forced RLS, and
// the definer functions that change them across tenants. replace_plugin_offer
// replaces an offer when its revision still matches (P7530 otherwise, mapped to
// ErrStale) and, in the same transaction, deletes the activations it no longer
// covers, a tenant pending deletion included, with a withdrawn event each.
// PluginActivationStore.Enable takes the shared lifecycle lock, holds the offer
// row through hold_plugin_offer, so an offer change waits for its commit, and
// inserts the activation and its event; Disable deletes and records the same
// way. ReplaceOffer and the purge notice begin read committed, whatever the
// connection default, so each sees what it waited for. The audit stays out of
// tenancy_events. tenant_purge_plugins, for the worker role, names the plugins a
// tenant ever enabled once its deletion is confirmed and due, and NULL
// otherwise: PurgeDue of a noticing LifecycleStore takes the exclusive lifecycle
// lock, checks it, calls the notice and purges the tenant in one transaction.
// forget_plugin, for the owner only, deletes everything the host keeps for a
// plugin. plugin_activated_tenants serves a plugin role its activated tenants.
// Migration 000037 aborts unless the NOLOGIN NOBYPASSRLS groups console_plugin
// and console_plugin_platform exist, and serves the frozen read views of
// plugins in the schema plugin_api_v1, owned by the migration owner and
// security barriers. Each tenant view returns the rows of the tenant the
// transaction selects in app.tenant_id, only while it is among the activated
// tenants of the calling login: both predicates are explicit, since the owner
// reads every user and tenants and tenant_domains have no row security.
// console_plugin reads the tenant views and executes plugin_activated_tenants,
// console_plugin_platform reads platform_tenants and platform_domains; no plugin
// role gets a core table. The rollback drops the views without CASCADE.
//
// PluginEventStore keeps the event cursor of each plugin and its latest
// failures (migration 000040), identifiers, times and reasons only. The
// application role reads the change feed through the SECURITY DEFINER
// functions plugin_event_bounds and plugin_event_page, which stop at the
// horizon and return identifiers only, never the publication tables. Acquire
// takes a session advisory lock on a dedicated connection, so one replica
// follows a plugin, and writes the cursor on that connection, so a lease whose
// session is gone writes nothing; a new cursor starts at the horizon. Read
// refreshes the horizon, then reads the floor and the page in one read-only
// repeatable-read snapshot, and reports an expired range below the floor.
// Advance moves the cursor forward only, and Fail records a failure, keeps the
// 100 most recent of the plugin and advances in one transaction.
// forget_plugin deletes both.
package persistence
