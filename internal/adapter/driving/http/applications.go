package httpadapter

import (
	"context"
	"net/http"
	"time"

	"github.com/axadrn/shadcn-templ/v2/components/badge"

	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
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
	Support(ctx context.Context, tenantID string) ([]appsyncdomain.TenantSupport, error)
}

// tenantAppLabel renders one tenant's status in one application, with the
// sync time in UTC.
func tenantAppLabel(status appsyncdomain.TenantAppStatus) string {
	var label string
	switch {
	case status.State == appsyncdomain.SyncError:
		label = "Error " + status.ErrorCode
	case status.Drift:
		label = "Drift since the sync of " + utcTime(status.SyncedAt)
	case status.Ready:
		label = "Ready, synced " + utcTime(status.SyncedAt)
	case status.State == appsyncdomain.SyncSynced:
		label = "Synced " + utcTime(status.SyncedAt) + ", not observed yet"
	default:
		label = "Pending"
	}
	if status.LastEventType != "" {
		label += "; last event " + status.LastEventType + " at " + utcTime(status.LastEventAt)
	}
	return label
}

func utcTime(at time.Time) string { return at.UTC().Format("15:04") + " UTC" }

func applicationStatusVariant(status appsyncdomain.Status) badge.Variant {
	switch status {
	case appsyncdomain.StatusReachable:
		return badge.VariantOutline
	case appsyncdomain.StatusUnhealthy:
		return badge.VariantSecondary
	default:
		return badge.VariantDestructive
	}
}

func (h *handler) platformApplications(w http.ResponseWriter, r *http.Request) {
	var apps []appsyncdomain.AppState
	if h.applications != nil {
		ctx, cancel := context.WithTimeout(r.Context(), applicationsReadBudget)
		defer cancel()
		apps = h.applications.Overview(ctx)
	}
	h.renderPageOrFragment(w, r, http.StatusOK, applicationsPage(apps), applicationsMain(apps))
}
