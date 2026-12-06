package ui

import (
	"context"
	"strings"

	"github.com/beewii/console/internal/i18n"
)

// Can is what the viewer may do, computed once per request by the handler
// from the role permissions. Templates read it and never compare role names.
type Can struct {
	ManageOrganizations bool
	ManageAccounts      bool
	ViewAuditLog        bool
	ManageTenant        bool
	ManagePlugins       bool
}

// Workspace reports whether any entry of the Workspace navigation group is
// permitted.
func (c Can) Workspace() bool {
	return c.ManageOrganizations || c.ManageAccounts || c.ViewAuditLog || c.ManageTenant || c.ManagePlugins
}

// Org is an organization the viewer belongs to, with the role it holds there
// and what that role permits.
type Org struct {
	Slug, Name, Role string
	ManageMembers    bool
	ManageTeams      bool
}

// Href is the organization's landing page in the shell: its overview for a
// manager, otherwise the home launcher.
func (o Org) Href() string {
	if o.ManageMembers {
		return "/o/" + o.Slug + "/overview"
	}
	return "/"
}

// App is an application in the switcher and on the home launcher. State is
// ready, pending, updating, or an error.
type App struct {
	ID, Name, URL string
	State         string
}

type Crumb struct{ Label, Href string }

// PluginLink is a navigation entry a plugin declares, which the viewer is
// granted. Full loads the page as a whole document: a plugin document, or a
// page whose forms may lead to an origin the plugin declares.
type PluginLink struct {
	Label, Href  string
	Active, Full bool
}

// PluginGroup is the plugin navigation of one organization.
type PluginGroup struct {
	Label string
	Links []PluginLink
}

// Shell is the user shell chrome around a tenant page.
type Shell struct {
	Title     string
	Section   string
	Crumbs    []Crumb
	UserName  string
	UserEmail string
	Workspace string
	// Org is the organization the current page belongs to; nil outside one.
	Org *Org
	// Orgs lists the organizations the viewer manages, for the selector.
	Orgs      []Org
	Apps      []App
	Can       Can
	Attention int
	Collapsed bool
	// PlatformHref is the platform administration entry: the first platform
	// page the viewer may open, empty when there is none.
	PlatformHref   string
	WorkspacesHref string
	// NoTenant hides the entries that need a tenant: a principal with none
	// selected reaches the user shell on the base host.
	NoTenant bool
	// Plugins are the plugin entries of the tenant console on a tenant host,
	// or of the principal pages on the base host; OrgPlugins the member
	// entries of each organization of the viewer.
	Plugins    []PluginLink
	OrgPlugins []PluginGroup
	// Theme is the browser's choice (system, light, or dark) and Path the
	// current page, where the theme switch returns.
	Theme, Path string
}

// PlatformCan says which platform pages and acts the viewer may open, one
// flag per platform permission, so templates never compare role names.
type PlatformCan struct {
	Tenants, CreateTenant, EditTenant, SuspendTenant, DeleteTenant bool
	Domains, Contacts, ManageContacts, AddOwner                    bool
	Applications, Plugins                                          bool
	Team, Audit                                                    bool
}

// PlatformShell is the administrator shell chrome on the base host.
type PlatformShell struct {
	Title     string
	Section   string
	Crumbs    []Crumb
	UserName  string
	UserEmail string
	Collapsed bool
	// WorkspaceHref returns to the viewer's workspaces.
	WorkspaceHref string
	Incidents     []Incident
	Attention     int
	Can           PlatformCan
	// Create offers tenant creation, which needs the permission and every
	// bootstrap family written locally.
	Create bool
	// Plugins links the platform plugin console, mounted in standalone mode
	// only, for a viewer who may use plugins.
	Plugins bool
	// PluginLinks are the plugin entries of the platform console.
	PluginLinks []PluginLink
	// NoTenant hides the entries that need a tenant.
	NoTenant    bool
	Theme, Path string
}

// Incident is an application that stopped answering, shown as a banner on
// every platform page. Href is empty for a viewer who may not read
// applications.
type Incident struct {
	App, Code, Href string
}

// Initials is the avatar and tile text for a name: the first letters of its
// first two words, or of an address when no name is known.
func Initials(name string) string {
	fields := strings.FieldsFunc(name, func(r rune) bool { return r == ' ' || r == '.' || r == '@' || r == '-' || r == '_' })
	var result []rune
	for _, field := range fields {
		if len(result) == 2 {
			break
		}
		result = append(result, []rune(strings.ToUpper(field))[0])
	}
	if len(result) == 0 {
		return "?"
	}
	return string(result)
}

// tint picks a stable tile tint for a name, so an application or an
// organization keeps its color across pages.
func tint(name string) string {
	tints := []string{"bg-tint-blue-soft text-tint-blue-strong", "bg-tint-teal-soft text-tint-teal-strong", "bg-tint-amber-soft text-tint-amber-strong", "bg-tint-rose-soft text-tint-rose-strong", "bg-tint-violet-soft text-tint-violet-strong", "bg-tint-slate-soft text-tint-slate-strong"}
	var sum int
	for _, r := range name {
		sum += int(r)
	}
	return tints[sum%len(tints)]
}

func t(ctx context.Context, key string, args ...any) string { return i18n.T(ctx, key, args...) }

func displayName(name, email string) string {
	if name != "" {
		return name
	}
	return email
}
