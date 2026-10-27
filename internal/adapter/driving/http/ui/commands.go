package ui

// userCommands lists the pages and actions of the user shell the viewer may
// open, so search never offers a page its role would refuse.
func userCommands(s Shell) []Command {
	commands := []Command{{Group: "Pages", Label: "Home", Href: "/"}}
	if s.Can.ManageAccounts {
		commands = append(commands, Command{Group: "Actions", Label: "Add people", Href: "/admin/accounts/new"})
	}
	if s.Can.ManageOrganizations {
		commands = append(commands, Command{Group: "Pages", Label: "Overview", Href: "/admin"}, Command{Group: "Pages", Label: "Organizations", Href: "/admin/organizations"}, Command{Group: "Pages", Label: "Applications", Href: "/admin/applications"})
	}
	if s.Can.ManageAccounts {
		commands = append(commands, Command{Group: "Pages", Label: "People", Href: "/admin/accounts"})
	}
	if s.Can.ManageAccounts && s.Can.ManageOrganizations {
		commands = append(commands, Command{Group: "Pages", Label: "Access review", Href: "/admin/access"})
	}
	if s.Can.ViewAuditLog {
		commands = append(commands, Command{Group: "Pages", Label: "Activity", Href: "/admin/audit"})
	}
	commands = append(commands, Command{Group: "Pages", Label: "Your access", Href: "/account/access"}, Command{Group: "Pages", Label: "Profile and sign-in", Href: "/account"})
	for _, org := range s.Orgs {
		commands = append(commands, Command{Group: "Organizations", Label: org.Name, Href: org.Href()})
		commands = append(commands, Command{Group: "Actions", Label: "Add member to " + org.Name, Href: "/o/" + org.Slug + "/members/new"})
	}
	return commands
}

func platformCommands(create bool) []Command {
	var commands []Command
	if create {
		commands = append(commands, Command{Group: "Actions", Label: "Create tenant", Href: "/platform/tenants/new"})
	}
	return append(commands, []Command{
		{Group: "Pages", Label: "Operations", Href: "/platform"},
		{Group: "Pages", Label: "Tenants", Href: "/platform/tenants"},
		{Group: "Pages", Label: "Applications", Href: "/platform/applications"},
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
