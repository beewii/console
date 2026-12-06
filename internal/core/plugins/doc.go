// Package plugins owns the offer of tenant plugins and their activation per
// tenant. The platform offers a tenant plugin to no tenant, to all, or to a
// listed set; each change is based on the revision the editor saw, and
// another one is domain.ErrStale. A tenant plugin is off for every tenant
// until its owner enables it, which needs the plugin offered to the tenant
// (domain.ErrNotOffered) and the tenant not pending deletion
// (domain.ErrDeleted). Enabling twice, or disabling a plugin that is off,
// changes nothing and calls no hook.
//
// The hooks follow the plugin SDK contract, and OnEnable and OnDisable never
// run while a database connection is held; NoticeTenantPurge runs inside the
// purge transaction of its caller. OnEnable runs before the activation is written, while
// the plugin still sees the tenant as off: its failure leaves the plugin off
// (domain.ErrHookFailed), and an activation refused after it is followed by
// OnDisable. OnDisable runs once a disable, or a withdrawal by a narrower
// offer, has committed, the withdrawal notices in the background; a
// withdrawal reaches a tenant pending deletion too, and the change holds even
// if the notice fails. Within one process the hooks of a tenant and plugin
// run one at a time, and an OnDisable is skipped once the plugin is on again. NoticeTenantPurge tells every plugin
// a tenant enabled once, and every platform plugin, before the purge, which
// goes on whatever they answer. Uninstall runs OnUninstall, then forgets the
// offer, activations, audit, grants and settings of the plugin, only once the
// hook succeeded.
//
// The activation audit names the tenant user who acted, or the platform for a
// withdrawal, and lives apart from the tenant journal. Authorization stays at
// the driving adapter: manage_plugins for the tenant owner, plugins.offer for
// the platform.
package plugins
