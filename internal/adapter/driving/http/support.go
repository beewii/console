package httpadapter

import (
	"context"
	"net/http"
	"strconv"

	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

type supportState struct {
	Tenant platformdomain.Tenant
	// Applications is nil when none is declared. Unavailable reports that
	// the console's own sync records could not be read.
	Applications []appsyncdomain.TenantSupport
	Unavailable  bool
}

// platformTenant is the read-only support view of one tenant: what each
// application holds for it, without any content. It writes nothing.
func (h *handler) platformTenant(w http.ResponseWriter, r *http.Request) {
	tenant, err := h.platform.Tenant(r.Context(), platformActor(r), r.PathValue("tenantID"))
	if err != nil {
		h.platformFailure(w, r, "read platform tenant", err)
		return
	}
	state := supportState{Tenant: tenant}
	if h.applications != nil {
		ctx, cancel := context.WithTimeout(r.Context(), applicationsReadBudget)
		supports, err := h.applications.Support(ctx, tenant.ID)
		cancel()
		if err != nil {
			h.logger.ErrorContext(r.Context(), "read tenant support view", "error", err)
			state.Unavailable = true
		}
		state.Applications = supports
		if state.Applications == nil && !state.Unavailable {
			state.Applications = []appsyncdomain.TenantSupport{}
		}
	}
	h.renderPageOrFragment(w, r, http.StatusOK, supportPage(state), supportMain(state))
}

func memberCount(support appsyncdomain.TenantSupport) string {
	return strconv.Itoa(support.ActiveMembers) + " active, " + strconv.Itoa(support.SuspendedMembers) + " suspended"
}

func settingsTitle(view appsyncdomain.SettingsView) string {
	if view.Organization == "" {
		return view.Label
	}
	return view.Label + " (" + view.Organization + ")"
}
