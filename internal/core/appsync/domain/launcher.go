package domain

import (
	"net"
	"net/url"
	"strings"
)

// Launch is one application card of the launcher for one organization.
type Launch struct {
	AppID, Name string
	// URL opens the application on the tenant host; empty until the tenant
	// has been synced into the application once.
	URL      string
	Status   TenantAppStatus
	Settings []Link
}

type Link struct{ Label, URL string }

// Launches builds the launcher cards in declaration order, leaving out
// headless applications, which have nothing to open. An application is
// openable once the tenant has been synced into it at least once, even if a
// later sync failed: the tenant exists there. Settings links are filled in
// with the organization slug and returned only when withSettings is set.
func Launches(apps []App, statuses []TenantAppStatus, tenantSlug, organizationSlug string, withSettings bool) []Launch {
	byApp := make(map[string]TenantAppStatus, len(statuses))
	for _, status := range statuses {
		byApp[status.AppID] = status
	}
	launches := make([]Launch, 0, len(apps))
	for _, app := range apps {
		if app.Headless {
			continue
		}
		status, ok := byApp[app.ID]
		if !ok {
			status = TenantAppStatus{AppID: app.ID, AppName: app.Name, State: SyncPending}
		}
		launch := Launch{AppID: app.ID, Name: app.Name, Status: status}
		if !status.SyncedAt.IsZero() {
			launch.URL = tenantURL(app, tenantSlug, app.LaunchPath)
			if withSettings {
				for _, link := range app.SettingsLinks {
					path := strings.ReplaceAll(link.Path, "{organization}", url.PathEscape(organizationSlug))
					launch.Settings = append(launch.Settings, Link{Label: link.Label, URL: tenantURL(app, tenantSlug, path)})
				}
			}
		}
		launches = append(launches, launch)
	}
	return launches
}

// tenantURL joins the tenant's host in the application, TenantHostname with
// the public scheme and port, and a request path that may carry a query.
func tenantURL(app App, tenantSlug, requestPath string) string {
	public, err := url.Parse(app.PublicURL)
	if err != nil {
		return ""
	}
	host := TenantHostname(tenantSlug, app)
	if port := public.Port(); port != "" {
		host = net.JoinHostPort(host, port)
	}
	if requestPath == "" {
		requestPath = "/"
	}
	return public.Scheme + "://" + host + requestPath
}
