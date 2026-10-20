package domain

import (
	"net/url"
	"strings"
)

// SupportRead is a collection of an application's settings that the support
// view reads for one tenant. Path contains {tenant} and may contain
// {organization}, which repeats the read for each of the tenant's
// organizations. Only Fields are ever shown, and only their scalar values:
// a read never renders anything else of the application's representations.
type SupportRead struct {
	Label, Path string
	Fields      []string
}

// Resolve fills the placeholders of a read's path with escaped identifiers.
func (r SupportRead) Resolve(tenantID, organizationID string) string {
	return strings.NewReplacer("{tenant}", url.PathEscape(tenantID), "{organization}", url.PathEscape(organizationID)).Replace(r.Path)
}

// PerOrganization reports whether the read repeats for each organization.
func (r SupportRead) PerOrganization() bool { return strings.Contains(r.Path, "{organization}") }

// Field is one shown value of a setting.
type Field struct{ Name, Value string }

// SettingRows are the rows a support read returned, each holding the read's
// fields in order. Truncated reports that the application held more rows
// than the view shows.
type SettingRows struct {
	Rows      [][]Field
	Truncated bool
}

// RemoteTenant is a tenant as an application holds it: its representation's
// slug, name and status, never anything else.
type RemoteTenant struct{ Slug, Name, Status string }

// SettingsView is one support read's result, for one organization when the
// read repeats per organization.
type SettingsView struct {
	Label, Organization string
	SettingRows
	// Code explains a read that failed; the others are still shown.
	Code string
}

// TenantSupport is what the support view shows of one tenant in one
// application: the application's reachability, the console's sync status,
// and what the application itself holds for the tenant. Every part that
// fails carries its own code without hiding the others.
type TenantSupport struct {
	App    App
	State  AppState
	Sync   TenantAppStatus
	Tenant RemoteTenant
	// TenantFound is false when the application does not hold the tenant.
	TenantFound bool
	TenantCode  string
	// ActiveMembers and SuspendedMembers count the tenant's members by
	// status; nothing else of a member is kept.
	ActiveMembers, SuspendedMembers int
	MembersCode                     string
	Settings                        []SettingsView
}

// MemberStatusCollection lists the members of one tenant keeping only their
// status, so the support view can count them without holding their emails.
func MemberStatusCollection(tenantID string) Collection {
	return Collection{Path: tenantPath(tenantID) + "/members", KeyField: "member_id", Fields: []string{"status"}}
}

// OrganizationSlugCollection lists the organizations of one tenant keeping
// only their slug, to label per-organization support reads.
func OrganizationSlugCollection(tenantID string) Collection {
	return Collection{Path: tenantPath(tenantID) + "/organizations", KeyField: "organization_id", Fields: []string{"slug"}}
}
