package httpadapter

import (
	"context"
	"net/http"
	"time"

	"github.com/templui/templui/v2/components/badge"

	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
)

// applicationsReadBudget bounds the reads behind one applications page, so the
// page renders before the public server's 30-second write timeout even when
// CONSOLE_APPSYNC_TIMEOUT is longer. Applications still unread at the deadline
// report a timeout; the others are listed.
const applicationsReadBudget = 20 * time.Second

type applicationDirectory interface {
	Overview(context.Context) []appsyncdomain.AppState
}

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
