package httpadapter

import (
	"context"
	"net/http"

	"github.com/templui/templui/v2/components/badge"

	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
)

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
		apps = h.applications.Overview(r.Context())
	}
	h.renderPageOrFragment(w, r, http.StatusOK, applicationsPage(apps), applicationsMain(apps))
}
