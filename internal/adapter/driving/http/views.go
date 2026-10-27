package httpadapter

import (
	"strconv"

	"github.com/a-h/templ"

	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
)

type tenantsState struct {
	Tenants       []authdomain.TenantAccess
	PlatformAdmin bool
}

func forbiddenAdminPage() templ.Component {
	return noticePage("Not permitted", "Not permitted", "Your account does not hold the role this page requires.")
}
func forbiddenAdminMain() templ.Component {
	return noticeMain("Not permitted", "Not permitted", "Your account does not hold the role this page requires.")
}

const controlPlaneNotice = "This managed deployment lets the external control plane own tenancy state, so the application console is read-only."

func controlPlanePage() templ.Component {
	return noticePage("Managed elsewhere", "Managed by the control plane", controlPlaneNotice)
}
func controlPlaneMain() templ.Component {
	return noticeMain("Managed elsewhere", "Managed by the control plane", controlPlaneNotice)
}

const lastOwnerNotice = "This is the last remaining owner. Appoint another owner before removing this one."

func lastOwnerPage() templ.Component {
	return noticePage("Last owner", "Last owner", lastOwnerNotice)
}
func lastOwnerMain() templ.Component {
	return noticeMain("Last owner", "Last owner", lastOwnerNotice)
}

func conflictPage() templ.Component {
	return noticePage("Conflict", "Conflict", "That value is already taken in this tenant.")
}
func conflictMain() templ.Component {
	return noticeMain("Conflict", "Conflict", "That value is already taken in this tenant.")
}

func invalidRequestPage() templ.Component {
	return noticePage("Invalid request", "Invalid request", "The submitted values are not valid.")
}
func invalidRequestMain() templ.Component {
	return noticeMain("Invalid request", "Invalid request", "The submitted values are not valid.")
}

func invalidTenantPage() templ.Component {
	return noticePage("Tenant unavailable", "Tenant unavailable", "That tenant is suspended or is not linked to your account.")
}
func invalidTenantMain() templ.Component {
	return noticeMain("Tenant unavailable", "Tenant unavailable", "That tenant is suspended or is not linked to your account.")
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

// plural writes a count with the singular or plural form that follows it.
func plural(count int, one, many string) string {
	if count == 1 {
		return "1 " + one
	}
	return strconv.Itoa(count) + " " + many
}
