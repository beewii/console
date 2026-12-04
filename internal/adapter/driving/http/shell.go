package httpadapter

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/a-h/templ"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

const platformAdminRole = "admin:platform"

// sidebarCookieName is the cookie the shadcn-templ sidebar script writes when
// the sidebar is toggled: "false" means collapsed to icons.
const sidebarCookieName = "sidebar_state"

// userShell gathers the chrome every user-shell page renders. A failed read of
// the organizations or the applications leaves the chrome without them rather
// than failing a page that does not depend on them. Without a tenant, on the
// base host, it reads neither.
func (h *handler) userShell(r *http.Request, section, title string, crumbs ...ui.Crumb) ui.Shell {
	tenant, identity := tenantFromRequest(r), identityFromRequest(r)
	s := ui.Shell{
		Title:          title,
		Section:        section,
		Crumbs:         crumbs,
		UserName:       identity.DisplayName,
		UserEmail:      identity.Email,
		Workspace:      tenant.Name,
		Can:            canFor(actorFromRequest(r).TenantRole),
		Collapsed:      sidebarCollapsed(r),
		WorkspacesHref: h.sharedURL("/tenants", nil),
		NoTenant:       tenant.ID == "",
		Theme:          themeFromRequest(r),
		Path:           r.URL.RequestURI(),
	}
	if s.Workspace == "" {
		s.Workspace = "Console"
	}
	if h.standalone && identity.PlatformRole == platformAdminRole {
		s.PlatformHref = h.sharedURL("/platform", nil)
	}
	var accesses []tenantdomain.OrganizationAccess
	if !s.NoTenant {
		var err error
		if accesses, err = h.tenancy.ListAccessibleOrganizations(r.Context(), tenant.ID, identity.ID); err != nil {
			h.logger.ErrorContext(r.Context(), "list organizations for shell", "error", err)
		}
	}
	for _, access := range accesses {
		if org := shellOrg(access, h.teamConsole != nil); org.ManageMembers {
			s.Orgs = append(s.Orgs, org)
		}
	}
	h.userPluginNavigation(r, &s, accesses)
	// The organization of the page selects the Organization group only when
	// the viewer manages it: a member page of another one keeps the group on
	// the organizations the viewer manages.
	if access, ok := r.Context().Value(organizationAccessKey).(tenantdomain.OrganizationAccess); ok {
		if org := shellOrg(access, h.teamConsole != nil); org.ManageMembers {
			s.Org = &org
		}
	}
	s.Apps = shellApps(h.launches(r, ""))
	return s
}

// launches reads the tenant's launcher within its budget. Settings links are
// filled in for organizationSlug when it is set and the viewer is a tenant
// owner. It returns nil when applications are not declared, the tenant host is
// unknown, or the read failed.
func (h *handler) launches(r *http.Request, organizationSlug string) []appsyncdomain.Launch {
	tenant := tenantFromRequest(r)
	if h.applications == nil || tenant.Slug == "" {
		return nil
	}
	withSettings := organizationSlug != "" && actorFromRequest(r).TenantRole.Permits(tenantdomain.PermissionManageOrganizations)
	ctx, cancel := context.WithTimeout(r.Context(), launcherReadBudget)
	defer cancel()
	launches, err := h.applications.Launches(ctx, tenant.ID, tenant.Slug, organizationSlug, withSettings)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "read application launcher", "error", err)
		return nil
	}
	return launches
}

// platformShell gathers the administrator chrome. Incidents come from the
// cached application overview so a page load does not read every
// application again.
func (h *handler) platformShell(r *http.Request, section, title string, crumbs ...ui.Crumb) ui.PlatformShell {
	identity := identityFromRequest(r)
	p := ui.PlatformShell{
		Title:         title,
		Section:       section,
		Crumbs:        crumbs,
		UserName:      identity.DisplayName,
		UserEmail:     identity.Email,
		Collapsed:     sidebarCollapsed(r),
		WorkspaceHref: "/tenants",
		Create:        h.localBootstrap(),
		Plugins:       h.platformPluginsConsole,
		PluginLinks:   h.platformPluginNavigation(r),
		NoTenant:      identity.TenantID == "",
		Theme:         themeFromRequest(r),
		Path:          r.URL.RequestURI(),
	}
	for _, state := range h.applicationOverview(r.Context()) {
		if state.Status == appsyncdomain.StatusUnreachable {
			p.Incidents = append(p.Incidents, ui.Incident{App: state.App.Name, Code: state.Code, Href: "/platform/applications/" + state.App.ID})
		}
	}
	return p
}

func canFor(role tenantdomain.TenantRole) ui.Can {
	return ui.Can{
		ManageOrganizations: role.Permits(tenantdomain.PermissionManageOrganizations),
		ManageAccounts:      role.Permits(tenantdomain.PermissionManageAccounts),
		ViewAuditLog:        role.Permits(tenantdomain.PermissionViewAuditLog),
		ManageTenant:        role.Permits(tenantdomain.PermissionManageTenant),
		ManagePlugins:       role.Permits(tenantdomain.PermissionManagePlugins),
	}
}

func shellOrg(access tenantdomain.OrganizationAccess, teams bool) ui.Org {
	return ui.Org{
		Slug:          access.Organization.Slug,
		Name:          access.Organization.Name,
		Role:          string(access.Role),
		ManageMembers: access.Role.Permits(tenantdomain.PermissionManageOrganizationMembers),
		ManageTeams:   teams && access.Role.Permits(tenantdomain.PermissionManageTeams),
	}
}

func shellApps(launches []appsyncdomain.Launch) []ui.App {
	apps := make([]ui.App, 0, len(launches))
	for _, launch := range launches {
		apps = append(apps, ui.App{ID: launch.AppID, Name: launch.Name, URL: launch.URL, State: launchStatus(launch)})
	}
	return apps
}

func sidebarCollapsed(r *http.Request) bool {
	cookie, err := r.Cookie(sidebarCookieName)
	return err == nil && cookie.Value == "false"
}

// overviewCacheTTL bounds how stale the platform incident banner and the
// operations page may be. Reading the applications costs one round trip to
// each of them, which a page load should not pay every time.
const overviewCacheTTL = 30 * time.Second

type overviewCache struct {
	mutex   sync.Mutex
	states  []appsyncdomain.AppState
	expires time.Time
}

// applicationOverview returns the declared applications' states, read at most
// once per overviewCacheTTL. Concurrent callers past expiry wait for one read.
func (h *handler) applicationOverview(ctx context.Context) []appsyncdomain.AppState {
	if h.applications == nil {
		return nil
	}
	h.overview.mutex.Lock()
	defer h.overview.mutex.Unlock()
	if h.overview.states != nil && time.Now().Before(h.overview.expires) {
		return h.overview.states
	}
	// The read outlives a cancelled request so its result can be cached, and
	// stays within the page budget.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), applicationsReadBudget)
	defer cancel()
	states := h.applications.Overview(ctx)
	if states == nil {
		states = []appsyncdomain.AppState{}
	}
	h.overview.states, h.overview.expires = states, time.Now().Add(overviewCacheTTL)
	return states
}

func (h *handler) renderUser(w http.ResponseWriter, r *http.Request, status int, s ui.Shell, body templ.Component) {
	h.renderPageOrFragment(w, r, status, userDocument(s, body), userFragment(s, body))
}

func (h *handler) renderHome(w http.ResponseWriter, r *http.Request, status int, s ui.Shell, body templ.Component) {
	h.renderPageOrFragment(w, r, status, homeDocument(s, body), homeFragment(s, body))
}

func (h *handler) renderPlatform(w http.ResponseWriter, r *http.Request, status int, p ui.PlatformShell, body templ.Component) {
	h.renderPageOrFragment(w, r, status, platformDocument(p, body), platformFragment(p, body))
}
