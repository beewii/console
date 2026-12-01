# Upgrading

Back up the database before every upgrade, apply migrations with the owner URL, then deploy the new `serve` and `worker`. Prefer a forward fix to a rollback once production writes happened.

## Source URL requirement

`CONSOLE_SOURCE_URL` is required outside development since the move to
AGPL-3.0-only. Every command that loads the configuration (`serve`, `worker`,
`migrate` and the others) fails validation without it. Set it to the public
https location of the source code of the deployed build, including your own
changes: every page links to it, as AGPLv3 section 13 requires. This change
ships in the same release as the plugin SDK (`pkg/pluginsdk`), which
`LICENSE-EXCEPTION` names. Before the release, check anonymously that the link
on the sign-in page serves the source of the released revision.

## Migrations 000006 and 000007

Migration `000006` is not compatible with old binaries. Stop replicas, back up
the database, apply it with the owner URL, deploy the new server and worker,
then verify every callback and hostname. The migration preserves accounts and
consolidates existing identity links; it explicitly aborts if one provider
subject maps to contradictory normalized emails. All old sessions and pending
browser flows are invalidated.

Migration `000007` is a forward-compatible repair required after `000006`. It
restores database-generated IDs for newly linked provider identities and grants
the application worker permission to delete expired outbox rows. Apply it
before accepting new sign-ins or running the standalone worker.

Rolling back 000006 discards new sessions, platform audit, and outbox history
and expands global identity links back onto tenant accounts. Treat rollback as
a maintenance operation and prefer a forward fix after production writes.

## Standalone Home bootstrap

The standalone Home bootstrap is an application-only change and applies only
to tenants created after deployment. It requires no migration and does not
backfill existing tenants. During a multi-replica rollout, briefly suspend
standalone tenant creation until every replica runs the new binary, so an older
replica cannot create a tenant without `Home`.

## Migration rollout notes

| Migration or change | Rollout requirement | Details |
|---|---|---|
| `000004` | The three `console*` roles exist before migrating | [Deployment](deployment.md#database-roles) |
| `000006`, `000007` | Stop replicas and back up; old sessions are invalidated | [Above](#migrations-000006-and-000007) |
| `000008_provisioning_reads` | Apply before the new binary; rollback invalidates list cursors | [Collections](../reference/provisioning-api.md#collections) |
| `000009_change_journal` | Stop old writers first; down destroys publication history | [Change journal](../reference/provisioning-api.md#change-journal) |
| `000010_change_feed_identity` | Apply before the new binary; stop older writers before conditional clients | [Reconstruction](../reference/provisioning-api.md#reconstruction) |
| `000011_webhooks` | Create `console_webhook` first; rollback destroys subscriptions | [Managed webhooks](../reference/webhooks.md#migration-and-maintenance) |
| `000012_provisioned_identities` | Pause provisioning and sign-ins, replace all replicas | [Members and identities](../reference/provisioning-api.md#members-and-identities) |
| `000013_backchannel_logout` | Deploy all replicas before activating provider delivery | [Authentication](../reference/authentication.md#oidc-back-channel-logout) |
| `000014_resource_publication` | Product resources publish through the journal | [Provisioning resources](../development/provisioning-resources.md) |
| `000015_leaf_resource_deletion` | Conditional deletion of domains and memberships | [Adopting and detaching](provisioning-adoption.md) |
| `000016_resource_lifecycle` | Coordinated rollout | [Resource lifecycle](resource-lifecycle.md) |
| `000017_teams` | Down refuses while teams exist | [Resource lifecycle](../reference/provisioning-api.md#resource-lifecycle) |
| `000018_app_sync`, `000019_app_observation` | Sync and observation cursors per application | [Applications](applications.md#outbound-provisioning) |
| `000021_member_sync_etags` | Member ETags per application | [Interface language](applications.md#interface-language) |
| `000025_principal_accounts` | Lets a `NOSUPERUSER NOBYPASSRLS` owner run sign-in functions | [Deployment](deployment.md#database-roles) |
| `000027_tenant_offboarding` | Scheduling and cancelling tenant deletion from the browser | [Resource lifecycle](resource-lifecycle.md#offboarding-a-local-tenant) |
| Owner advisory locks (no migration) | Suspend owner-changing writes until every replica runs the version | [Last-owner guard](../reference/provisioning-api.md#last-owner-guard) |
| Member email detachment (no migration) | Pause email-changing provisioning writes during the rollout | [Members and identities](../reference/provisioning-api.md#members-and-identities) |
| First `worker` start on standalone | Deletes history older than the change retentions: set them first | [Worker](../reference/webhooks.md#worker) |
