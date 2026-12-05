package httpadapter

import (
	"context"
	"net/http"
	"time"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// applicationsReadBudget bounds the reads behind one applications page, so the
// page renders before the public server's 30-second write timeout even when
// CONSOLE_APPSYNC_TIMEOUT is longer. Applications still unread at the deadline
// report a timeout; the others are listed.
const applicationsReadBudget = 20 * time.Second

// launcherReadBudget bounds the launcher's read of the console's own sync
// records; past it the organization page renders without the launcher.
const launcherReadBudget = 5 * time.Second

type applicationDirectory interface {
	Overview(context.Context) []appsyncdomain.AppState
	TenantStatuses(context.Context, []string) (map[string][]appsyncdomain.TenantAppStatus, error)
	Launches(ctx context.Context, tenantID, tenantSlug, organizationSlug string, withSettings bool) ([]appsyncdomain.Launch, error)
}

// tenantAppLabel renders one tenant's status in one application, with the
// sync time in UTC.
func tenantAppLabel(ctx context.Context, status appsyncdomain.TenantAppStatus) string {
	var label string
	switch {
	case status.State == appsyncdomain.SyncError:
		label = t(ctx, "status.error_code", status.ErrorCode)
	case status.Drift:
		label = t(ctx, "applications.tenant_state.drift", utcTime(status.SyncedAt))
	case status.Ready:
		label = t(ctx, "applications.tenant_state.ready", utcTime(status.SyncedAt))
	case status.State == appsyncdomain.SyncSynced:
		label = t(ctx, "applications.tenant_state.synced", utcTime(status.SyncedAt))
	default:
		label = t(ctx, "status.pending")
	}
	if status.LastEventType != "" {
		label += t(ctx, "applications.tenant_state.last_event", status.LastEventType, utcTime(status.LastEventAt))
	}
	return label
}

func utcTime(at time.Time) string { return at.UTC().Format("15:04") + " UTC" }

// freshOverview reads every application now, within the page budget, and
// refreshes the cache the other platform pages read.
func (h *handler) freshOverview(r *http.Request) []appsyncdomain.AppState {
	if h.applications == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), applicationsReadBudget)
	defer cancel()
	states := h.applications.Overview(ctx)
	if states == nil {
		states = []appsyncdomain.AppState{}
	}
	h.overview.mutex.Lock()
	h.overview.states, h.overview.expires = states, time.Now().Add(overviewCacheTTL)
	h.overview.mutex.Unlock()
	return states
}

func (h *handler) platformApplications(w http.ResponseWriter, r *http.Request) {
	apps := h.freshOverview(r)
	h.renderPlatform(w, r, http.StatusOK, h.platformShell(r, "applications", t(r.Context(), "nav.applications"), ui.Crumb{Label: t(r.Context(), "nav.applications")}), applicationsMain(apps))
}

type applicationPageState struct {
	State   appsyncdomain.AppState
	Tenants []applicationTenant
	Unread  bool
	// ShowTenants is false for a viewer who may not read tenants: the page
	// then reads none and leaves their section out.
	ShowTenants bool
}

type applicationTenant struct {
	Tenant platformdomain.Tenant
	Status appsyncdomain.TenantAppStatus
}

// platformApplication is one application's page: what it answered, which
// families it writes, the bindings the console writes to it, and where each
// tenant stands in it.
func (h *handler) platformApplication(w http.ResponseWriter, r *http.Request) {
	var state applicationPageState
	found := false
	for _, app := range h.freshOverview(r) {
		if app.App.ID == r.PathValue("appID") {
			state.State, found = app, true
		}
	}
	if !found {
		h.notFound(w, r)
		return
	}
	if state.ShowTenants = h.platformCan(r, platformdomain.PermissionTenantsRead); state.ShowTenants {
		rows, unread, err := h.tenantRows(r)
		if err != nil {
			h.platformFailure(w, r, "list platform tenants", err)
			return
		}
		state.Unread = unread
		for _, row := range rows {
			for _, status := range row.Apps {
				if status.AppID == state.State.App.ID {
					state.Tenants = append(state.Tenants, applicationTenant{Tenant: row.Tenant, Status: status})
				}
			}
		}
	}
	name := state.State.App.Name
	h.renderPlatform(w, r, http.StatusOK, h.platformShell(r, "applications", name, ui.Crumb{Label: t(r.Context(), "nav.applications"), Href: "/platform/applications"}, ui.Crumb{Label: name}), applicationMain(state))
}
