package ui

import "context"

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

func platformCommands(ctx context.Context, create bool) []Command {
	pages := t(ctx, "search.group.pages")
	var commands []Command
	if create {
		commands = append(commands, Command{Group: t(ctx, "search.group.actions"), Label: t(ctx, "search.action.create_tenant"), Href: "/platform/tenants/new"})
	}
	return append(commands, []Command{
		{Group: pages, Label: t(ctx, "nav.operations"), Href: "/platform"},
		{Group: pages, Label: t(ctx, "nav.tenants"), Href: "/platform/tenants"},
		{Group: pages, Label: t(ctx, "nav.applications"), Href: "/platform/applications"},
	}...)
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
