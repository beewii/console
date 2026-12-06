package ui

import (
	"context"

	"github.com/a-h/templ"
)

// userCommands lists the pages and actions of the user shell the viewer may
// open, so search never offers a page its role would refuse.
func userCommands(ctx context.Context, s Shell) []Command {
	pages, actions := t(ctx, "search.group.pages"), t(ctx, "search.group.actions")
	commands := []Command{{Group: pages, Label: t(ctx, "nav.home"), Href: "/"}}
	if s.Can.ManageAccounts {
		commands = append(commands, Command{Group: actions, Label: t(ctx, "search.action.add_people"), Href: "/admin/accounts/new"})
	}
	if s.Can.ManageOrganizations {
		commands = append(commands, Command{Group: pages, Label: t(ctx, "nav.overview"), Href: "/admin"}, Command{Group: pages, Label: t(ctx, "nav.organizations"), Href: "/admin/organizations"}, Command{Group: pages, Label: t(ctx, "nav.applications"), Href: "/admin/applications"})
	}
	if s.Can.ManageAccounts {
		commands = append(commands, Command{Group: pages, Label: t(ctx, "nav.people"), Href: "/admin/accounts"})
	}
	if s.Can.ManageAccounts && s.Can.ManageOrganizations {
		commands = append(commands, Command{Group: pages, Label: t(ctx, "nav.access_review"), Href: "/admin/access"})
	}
	if s.Can.ViewAuditLog {
		commands = append(commands, Command{Group: pages, Label: t(ctx, "nav.activity"), Href: "/admin/audit"})
	}
	if s.Can.ManagePlugins {
		commands = append(commands, Command{Group: pages, Label: t(ctx, "nav.plugins"), Href: "/admin/plugins"})
	}
	if s.Can.ManageTenant {
		commands = append(commands, Command{Group: pages, Label: t(ctx, "nav.settings"), Href: "/admin/settings"})
	}
	if !s.NoTenant {
		commands = append(commands, Command{Group: pages, Label: t(ctx, "nav.your_access"), Href: "/account/access"})
	}
	commands = append(commands, Command{Group: pages, Label: t(ctx, "nav.profile"), Href: "/account"})
	for _, org := range s.Orgs {
		commands = append(commands, Command{Group: t(ctx, "search.group.organizations"), Label: org.Name, Href: org.Href()})
		commands = append(commands, Command{Group: actions, Label: t(ctx, "search.action.add_member_to", org.Name), Href: "/o/" + org.Slug + "/members/new"})
	}
	return commands
}

// platformCommands lists the platform pages and acts the viewer may open.
func platformCommands(ctx context.Context, p PlatformShell) []Command {
	pages := t(ctx, "search.group.pages")
	var commands []Command
	if p.Create {
		commands = append(commands, Command{Group: t(ctx, "search.group.actions"), Label: t(ctx, "search.action.create_tenant"), Href: "/platform/tenants/new"})
	}
	if p.Can.Tenants {
		commands = append(commands, Command{Group: pages, Label: t(ctx, "nav.operations"), Href: "/platform"}, Command{Group: pages, Label: t(ctx, "nav.tenants"), Href: "/platform/tenants"})
	}
	if p.Can.Applications {
		commands = append(commands, Command{Group: pages, Label: t(ctx, "nav.applications"), Href: "/platform/applications"})
	}
	if p.Plugins {
		commands = append(commands, Command{Group: pages, Label: t(ctx, "nav.plugins"), Href: "/platform/plugins"})
	}
	if p.Can.Team {
		commands = append(commands, Command{Group: pages, Label: t(ctx, "nav.team"), Href: "/platform/team"}, Command{Group: pages, Label: t(ctx, "nav.roles"), Href: "/platform/roles"})
	}
	if p.Can.Audit {
		commands = append(commands, Command{Group: pages, Label: t(ctx, "nav.audit"), Href: "/platform/audit"})
	}
	return commands
}

// searchAttributes queries searchURL as the viewer types; an empty URL leaves
// the dialog to its commands.
func searchAttributes(searchURL string) templ.Attributes {
	if searchURL == "" {
		return templ.Attributes{"name": "q"}
	}
	return templ.Attributes{"name": "q", "hx-get": searchURL, "hx-trigger": "input changed delay:250ms", "hx-target": "#console-search-results", "hx-swap": "innerHTML"}
}

// platformSearchPath is the tenant search of the platform dialog, empty for a
// viewer who may not read tenants.
func platformSearchPath(can PlatformCan) string {
	if can.Tenants {
		return "/platform/search"
	}
	return ""
}

// commandGroups returns the group names in first-seen order.
func commandGroups(commands []Command) []string {
	var groups []string
	seen := map[string]bool{}
	for _, c := range commands {
		if !seen[c.Group] {
			seen[c.Group] = true
			groups = append(groups, c.Group)
		}
	}
	return groups
}
