package httpadapter

import (
	"github.com/a-h/templ"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
)

type tenantsState struct {
	Tenants []authdomain.TenantAccess
	// PlatformHref is the first platform page the viewer may open, empty when
	// there is none.
	PlatformHref string
	// Plugins are the principal pages of the platform plugins.
	Plugins []ui.PluginLink
}

func forbiddenAdminPage() templ.Component {
	return noticePage("notice.forbidden.title", "notice.forbidden.title", "notice.forbidden.message")
}
func forbiddenAdminMain() templ.Component {
	return noticeMain("notice.forbidden.title", "notice.forbidden.title", "notice.forbidden.message")
}

func controlPlanePage() templ.Component {
	return noticePage("notice.control_plane.title", "notice.control_plane.heading", "notice.control_plane.message")
}
func controlPlaneMain() templ.Component {
	return noticeMain("notice.control_plane.title", "notice.control_plane.heading", "notice.control_plane.message")
}

func conflictPage() templ.Component {
	return noticePage("notice.conflict.title", "notice.conflict.title", "notice.conflict.message")
}
func conflictMain() templ.Component {
	return noticeMain("notice.conflict.title", "notice.conflict.title", "notice.conflict.message")
}

func memberLimitPage() templ.Component {
	return noticePage("notice.member_limit.title", "notice.member_limit.title", "notice.member_limit.message")
}
func memberLimitMain() templ.Component {
	return noticeMain("notice.member_limit.title", "notice.member_limit.title", "notice.member_limit.message")
}

func refusedPage() templ.Component {
	return noticePage("notice.refused.title", "notice.refused.title", "notice.refused.message")
}
func refusedMain() templ.Component {
	return noticeMain("notice.refused.title", "notice.refused.title", "notice.refused.message")
}

func invalidRequestPage() templ.Component {
	return noticePage("notice.invalid_request.title", "notice.invalid_request.title", "notice.invalid_request.message")
}
func invalidRequestMain() templ.Component {
	return noticeMain("notice.invalid_request.title", "notice.invalid_request.title", "notice.invalid_request.message")
}

func pluginUnavailablePage() templ.Component {
	return noticePage("notice.plugin_unavailable.title", "notice.plugin_unavailable.title", "notice.plugin_unavailable.message")
}
func pluginUnavailableMain() templ.Component {
	return noticeMain("notice.plugin_unavailable.title", "notice.plugin_unavailable.title", "notice.plugin_unavailable.message")
}

func pluginUpstreamPage() templ.Component {
	return noticePage("notice.plugin_upstream.title", "notice.plugin_upstream.title", "notice.plugin_upstream.message")
}
func pluginUpstreamMain() templ.Component {
	return noticeMain("notice.plugin_upstream.title", "notice.plugin_upstream.title", "notice.plugin_upstream.message")
}

func invalidTenantPage() templ.Component {
	return noticePage("notice.invalid_tenant.title", "notice.invalid_tenant.title", "notice.invalid_tenant.message")
}
func invalidTenantMain() templ.Component {
	return noticeMain("notice.invalid_tenant.title", "notice.invalid_tenant.title", "notice.invalid_tenant.message")
}

// launchStatus is the card badge: ready once the tenant is synced into the
// application and observed there, updating while a change made outside the
// console waits for its reconciliation, pending before, or the error code of
// a failed sync, which does not prevent opening an application already
// synced.
func launchStatus(launch appsyncdomain.Launch) string {
	switch {
	case launch.Status.State == appsyncdomain.SyncError:
		return "error " + launch.Status.ErrorCode
	case launch.Status.Drift:
		return "updating"
	case launch.Status.Ready:
		return "ready"
	default:
		return string(appsyncdomain.SyncPending)
	}
}
