package domain

import (
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
)

var (
	// ErrHistoryExpired means the change feed no longer holds the position
	// after which a reader asked; only a full pass can recover.
	ErrHistoryExpired = errors.New("change history expired")
	// ErrTenantNotFound means the tenant was purged; nothing remains to send.
	ErrTenantNotFound = errors.New("tenant not found")
	// ErrIncompatible means the application speaks another contract.
	ErrIncompatible = errors.New("application contract is incompatible")
)

// Statuses sent to applications. A deleted resource is sent as suspended:
// the console never removes anything from an application (decision D1).
const (
	ResourceActive    = "active"
	ResourceSuspended = "suspended"
)

// TenantSnapshot is the desired state of one tenant, read in one transaction.
// Statuses are active, suspended or deleted. Every lifecycle deletion stamped
// before ReadAt is part of the snapshot, so a reconciliation sent from it
// carries those suspensions; the purge waits for one per application.
type TenantSnapshot struct {
	ID, Slug, Name, Status string
	ReadAt                 time.Time
	// HadConsoleDomain reports that the tenant has ever had a console
	// hostname, recorded by the console itself when the hostname was created.
	HadConsoleDomain bool
	// DomainStatuses holds the status of each console hostname of the tenant.
	DomainStatuses  []string
	Organizations   []Organization
	Members         []Member
	Memberships     []Membership
	Teams           []Team
	TeamMemberships []TeamMembership
}

type Organization struct{ ID, Slug, Name, Status string }

// Member is one tenant account. Locale is the person's interface language, a
// canonical tag or empty, sent only to an application whose contract carries
// it (App.MemberLocale).
type Member struct{ ID, Email, DisplayName, Locale, TenantRole, Status string }

type Membership struct{ OrganizationID, MemberID, Role, Status string }

type Team struct{ OrganizationID, ID, Slug, Name, Status string }

type TeamMembership struct{ OrganizationID, TeamID, MemberID, Status string }

// Write is one idempotent PUT below the application's provisioning origin.
// RequestID, when set, is sent as X-Request-ID, so the event the write causes
// can be told apart from changes the console did not make. IfMatch, when set,
// is sent as If-Match, so a write never overwrites a change it has not read.
type Write struct {
	Path      string
	Body      map[string]string
	RequestID string
	IfMatch   string
}

// TenantHostname is the tenant's host in an application: the tenant slug as a
// label below the application's public hostname.
func TenantHostname(slug string, app App) string {
	public, err := url.Parse(app.PublicURL)
	if err != nil {
		return ""
	}
	return slug + "." + strings.ToLower(public.Hostname())
}

func tenantPath(tenantID string) string { return "/v1/tenants/" + tenantID }

// MemberPath is the unit path of one member.
func MemberPath(tenantID, memberID string) string {
	return tenantPath(tenantID) + "/members/" + memberID
}

// ParseMemberPath returns the keys of a member unit path; ok is false for any
// other path.
func ParseMemberPath(path string) (tenantID, memberID string, ok bool) {
	parts := strings.Split(path, "/")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "v1" || parts[2] != "tenants" || parts[4] != "members" || parts[3] == "" || parts[5] == "" {
		return "", "", false
	}
	return parts[3], parts[5], true
}

// MemberBody is the PUT representation of a member. The locale is sent only
// when locale is set, for an application whose contract carries it, and is
// omitted when empty, which clears it there.
func MemberBody(member Member, locale bool) map[string]string {
	body := map[string]string{"email": member.Email, "tenant_role": member.TenantRole, "status": sent(member.Status)}
	if member.DisplayName != "" {
		body["display_name"] = member.DisplayName
	}
	if locale && member.Locale != "" {
		body["locale"] = member.Locale
	}
	return body
}

func organizationPath(tenantID, organizationID string) string {
	return tenantPath(tenantID) + "/organizations/" + organizationID
}

func teamPath(tenantID, organizationID, teamID string) string {
	return organizationPath(tenantID, organizationID) + "/teams/" + teamID
}

// DomainPath is the unit path of one of the tenant's hostnames.
func DomainPath(tenantID, hostname string) string {
	return tenantPath(tenantID) + "/domains/" + hostname
}

// BindingPath is the unit path of the tenant's service binding to the
// provider serviceID.
func BindingPath(tenantID, serviceID string) string {
	return tenantPath(tenantID) + "/service-bindings/" + serviceID
}

// BindingEndpoint is where the tenant reaches the provider: the scheme and
// port of its public URL, the tenant's host in it (TenantHostname), then its
// API path, kept as configured: a percent-encoded segment is not escaped again.
func BindingEndpoint(slug string, binding Binding) string {
	public, err := url.Parse(binding.PublicURL)
	if err != nil {
		return ""
	}
	apiPath, err := url.Parse(binding.APIPath)
	if err != nil {
		return ""
	}
	host := TenantHostname(slug, App{PublicURL: binding.PublicURL})
	if port := public.Port(); port != "" {
		host += ":" + port
	}
	return (&url.URL{Scheme: public.Scheme, Host: host, Path: apiPath.Path, RawPath: apiPath.RawPath}).String()
}

// Hosts is what the console recorded about the tenant's hostnames in one
// application. Previous lists every hostname sent before, so that a slug
// change suspends the old ones.
type Hosts struct {
	Previous []string
}

// Plan returns the writes that make app match snapshot, parents first. Active
// owners are written before every other member and membership, so that a
// promotion always lands before the demotion or suspension it allows; the
// applications refuse to lose their last owner. Teams and team memberships
// come last, once their organization memberships exist.
//
// The application gets one domain, TenantHostname. It is suspended when the
// tenant has console hostnames and none of them is active, so suspending the
// console domain suspends the tenant's host everywhere. A tenant whose console
// hostnames have all been deleted is suspended too: the console keeps no
// trace of a deleted domain's status, so it cannot tell a suspended one from
// an active one, and removing the last hostname removes the tenant's host. A
// tenant that never had a console hostname keeps an active host. A deleted
// tenant's host is suspended before its purge can erase the hostnames sent,
// so a purged UUID provisioned again under another slug finds its old host
// suspended. Every previous hostname is suspended. Identities are never sent: members are
// linked by verified email (decision D5). A member's locale is sent only to an
// application whose contract carries it (App.MemberLocale).
//
// After the domains comes one service binding per provider app calls, keyed by
// the provider's ID: its endpoint on the tenant's host in the provider, its
// audience, and a status suspended whenever the tenant or its host is, so
// that the consumer explains the refusal before calling. A binding grants
// nothing: the provider still enforces its own suspensions. It is written
// without waiting for the provider's own sync, which the consumer explains as
// a missing tenant meanwhile.
func Plan(snapshot TenantSnapshot, app App, hosts Hosts) []Write {
	tenant := tenantPath(snapshot.ID)
	writes := []Write{{Path: tenant, Body: map[string]string{"slug": snapshot.Slug, "name": snapshot.Name, "status": sent(snapshot.Status)}}}

	host := TenantHostname(snapshot.Slug, app)
	domainStatus := ResourceActive
	if snapshot.Status == "deleted" ||
		(len(snapshot.DomainStatuses) > 0 && !slices.Contains(snapshot.DomainStatuses, ResourceActive)) ||
		(len(snapshot.DomainStatuses) == 0 && snapshot.HadConsoleDomain) {
		domainStatus = ResourceSuspended
	}
	writes = append(writes, Write{Path: DomainPath(snapshot.ID, host), Body: map[string]string{"status": domainStatus}})
	for _, previous := range hosts.Previous {
		if previous != host {
			writes = append(writes, Write{Path: DomainPath(snapshot.ID, previous), Body: map[string]string{"status": ResourceSuspended}})
		}
	}
	bindingStatus := ResourceActive
	if sent(snapshot.Status) != ResourceActive || domainStatus != ResourceActive {
		bindingStatus = ResourceSuspended
	}
	for _, binding := range app.Bindings {
		writes = append(writes, Write{Path: BindingPath(snapshot.ID, binding.ServiceID), Body: map[string]string{"endpoint": BindingEndpoint(snapshot.Slug, binding), "audience": binding.Audience, "status": bindingStatus}})
	}

	for _, organization := range snapshot.Organizations {
		writes = append(writes, Write{Path: organizationPath(snapshot.ID, organization.ID), Body: map[string]string{"slug": organization.Slug, "name": organization.Name, "status": sent(organization.Status)}})
	}

	members := slices.Clone(snapshot.Members)
	sort.SliceStable(members, func(i, j int) bool {
		return activeOwner(members[i].TenantRole, members[i].Status) && !activeOwner(members[j].TenantRole, members[j].Status)
	})
	for _, member := range members {
		writes = append(writes, Write{Path: MemberPath(snapshot.ID, member.ID), Body: MemberBody(member, app.MemberLocale)})
	}

	memberships := slices.Clone(snapshot.Memberships)
	sort.SliceStable(memberships, func(i, j int) bool {
		return activeOwner(memberships[i].Role, memberships[i].Status) && !activeOwner(memberships[j].Role, memberships[j].Status)
	})
	for _, membership := range memberships {
		writes = append(writes, Write{Path: organizationPath(snapshot.ID, membership.OrganizationID) + "/members/" + membership.MemberID, Body: map[string]string{"role": membership.Role, "status": sent(membership.Status)}})
	}

	for _, team := range snapshot.Teams {
		writes = append(writes, Write{Path: teamPath(snapshot.ID, team.OrganizationID, team.ID), Body: map[string]string{"slug": team.Slug, "name": team.Name, "status": sent(team.Status)}})
	}
	for _, membership := range snapshot.TeamMemberships {
		writes = append(writes, Write{Path: teamPath(snapshot.ID, membership.OrganizationID, membership.TeamID) + "/members/" + membership.MemberID, Body: map[string]string{"status": sent(membership.Status)}})
	}
	return writes
}

func sent(status string) string {
	if status == ResourceActive {
		return ResourceActive
	}
	return ResourceSuspended
}

func activeOwner(role, status string) bool { return role == "owner" && status == ResourceActive }

// Collection is a child list of an application. The console deletes
// organization memberships, teams and team memberships as rows, and a purged
// tenant's UUID may be provisioned again, so a snapshot cannot show what an
// application still holds; the syncer lists these collections to find it.
// KeyField names the item key that completes a unit path: a canonical UUID,
// or an application ID when NamedKey is set. Fields are the contract's
// required PUT fields and Optional its optional ones; an application's
// extension fields are never read, so never written back.
type Collection struct {
	Path, KeyField string
	NamedKey       bool
	Fields         []string
	Optional       []string
}

// OrganizationCollection lists the organizations of one tenant.
func OrganizationCollection(tenantID string) Collection {
	return Collection{Path: tenantPath(tenantID) + "/organizations", KeyField: "organization_id", Fields: []string{"slug", "name", "status"}}
}

// MemberCollection lists the members of one tenant.
func MemberCollection(tenantID string) Collection {
	return Collection{Path: tenantPath(tenantID) + "/members", KeyField: "member_id", Fields: []string{"email", "tenant_role", "status"}, Optional: []string{"display_name", "locale"}}
}

// MembershipCollection lists the memberships of one organization.
func MembershipCollection(tenantID, organizationID string) Collection {
	return Collection{Path: organizationPath(tenantID, organizationID) + "/members", KeyField: "member_id", Fields: []string{"role", "status"}}
}

// TeamCollection lists the teams of one organization.
func TeamCollection(tenantID, organizationID string) Collection {
	return Collection{Path: organizationPath(tenantID, organizationID) + "/teams", KeyField: "team_id", Fields: []string{"slug", "name", "status"}}
}

// TeamMembershipCollection lists the members of one team.
func TeamMembershipCollection(tenantID, organizationID, teamID string) Collection {
	return Collection{Path: teamPath(tenantID, organizationID, teamID) + "/members", KeyField: "member_id", Fields: []string{"status"}}
}

// BindingCollection lists the service bindings of one tenant, keyed by
// provider application ID.
func BindingCollection(tenantID string) Collection {
	return Collection{Path: tenantPath(tenantID) + "/service-bindings", KeyField: "service_id", NamedKey: true, Fields: []string{"endpoint", "audience", "status"}}
}

// ListPage is one page of a collection; Next is empty on the last page.
type ListPage struct {
	Resources []Resource
	Next      string
}

// Resource is one item an application holds: its unit path, the key that
// completes it, and its representation.
type Resource struct {
	Path, ID       string
	Representation map[string]string
}

// Stale returns a suspension for every active resource an application holds
// that Plan no longer declares, such as a membership removed in the console or
// an organization or member of a purged tenant whose UUID was provisioned
// again. The representation is sent back unchanged except for its status.
//
// Children of an organization are suspended only while the console declares
// that organization active. Below a suspended, deleted or purged organization
// they grant no access, and the applications refuse to suspend its last owner
// membership whatever the organization's status: trying would be rejected on
// every pass and hold the tenant's purges back forever. Should the
// organization become active again, the next sync suspends them.
func Stale(snapshot TenantSnapshot, app App, held []Resource) []Write {
	declared := make(map[string]struct{})
	for _, write := range Plan(snapshot, app, Hosts{}) {
		declared[write.Path] = struct{}{}
	}
	activeOrganizations := make(map[string]bool, len(snapshot.Organizations))
	for _, organization := range snapshot.Organizations {
		activeOrganizations[organization.ID] = organization.Status == ResourceActive
	}
	organizations := tenantPath(snapshot.ID) + "/organizations/"
	var writes []Write
	for _, resource := range held {
		if _, ok := declared[resource.Path]; ok || resource.Representation["status"] != ResourceActive {
			continue
		}
		if rest, ok := strings.CutPrefix(resource.Path, organizations); ok {
			if organizationID, _, child := strings.Cut(rest, "/"); child && !activeOrganizations[organizationID] {
				continue
			}
		}
		body := maps.Clone(resource.Representation)
		body["status"] = ResourceSuspended
		writes = append(writes, Write{Path: resource.Path, Body: body})
	}
	return writes
}

// transportCodes are the codes of a call that got no response. A call that
// got an unusable response (invalid_response, response_too_large) or was never
// sent (invalid_request, invalid_destination) has no status either, but
// retrying it unchanged cannot help.
var transportCodes = []string{"connection_failed", "timeout", "tls_failed"}

// NoResponse reports a call that got no answer at all: whether the
// application applied it is unknown.
func NoResponse(err error) bool {
	var requestErr *RequestError
	return errors.As(err, &requestErr) && requestErr.Status == 0 && slices.Contains(transportCodes, requestErr.Code)
}

// AppWide reports whether a failure concerns the whole application rather
// than one tenant: no response, rate limiting or an incompatible contract. A
// pass stops on it instead of trying every tenant against an application that
// cannot answer. An error of the console itself, such as one tenant's
// snapshot failing to read, is not: that tenant is retried on its own, and a
// console database that is down still stops the pass when it saves the cursor.
func AppWide(err error) bool {
	if errors.Is(err, ErrIncompatible) {
		return true
	}
	var requestErr *RequestError
	if !errors.As(err, &requestErr) {
		return false
	}
	return (requestErr.Status == 0 && slices.Contains(transportCodes, requestErr.Code)) || requestErr.Status == http.StatusTooManyRequests
}

// Conflict reports a write refused because another resource of the
// application still holds one of its unique values, such as an email moving
// between two members. Another write of the same tenant may release it.
func Conflict(err error) bool {
	var requestErr *RequestError
	return errors.As(err, &requestErr) && requestErr.Status == http.StatusConflict && requestErr.Code == "conflict"
}

// ParentMissing reports a write refused because its parent is not stored in
// the application, such as a membership whose team was refused.
func ParentMissing(err error) bool {
	var requestErr *RequestError
	return errors.As(err, &requestErr) && requestErr.Code == "parent_not_found"
}

// Transient reports whether a failed call may succeed unchanged later: no
// response, a timeout, rate limiting, a server error, or a parent that the
// application has not stored yet. Anything else is a rejection of the content.
// An error from the console itself, such as its database, is transient.
func Transient(err error) bool {
	if errors.Is(err, ErrIncompatible) {
		return true
	}
	var requestErr *RequestError
	if !errors.As(err, &requestErr) {
		return true
	}
	switch {
	case requestErr.Status == 0 && slices.Contains(transportCodes, requestErr.Code),
		requestErr.Status == http.StatusRequestTimeout, requestErr.Status == http.StatusTooManyRequests,
		requestErr.Status >= 500, requestErr.Code == "parent_not_found":
		return true
	}
	return false
}

// RetryAfterOf returns the delay an application asked for, or zero.
func RetryAfterOf(err error) time.Duration {
	var requestErr *RequestError
	if errors.As(err, &requestErr) {
		return requestErr.RetryAfter
	}
	return 0
}

// TenantSync is the last outcome of reconciling one tenant into one
// application. SyncedAt is the ReadAt of the last snapshot fully sent, zero
// until one is; a later failure sets ErrorCode and keeps it.
type TenantSync struct {
	AppID, TenantID string
	AttemptedAt     time.Time
	SyncedAt        time.Time
	ErrorCode       string
	// CompletedAt is when the last successful sync finished writing, in store
	// time; it is recorded by the store and zero for syncs recorded before it
	// was kept.
	CompletedAt time.Time
}

type SyncState string

const (
	SyncPending SyncState = "pending"
	SyncSynced  SyncState = "synced"
	SyncError   SyncState = "error"
)

// TenantAppStatus is what the platform page and the launcher show for one
// tenant in one application.
type TenantAppStatus struct {
	AppID, AppName string
	State          SyncState
	SyncedAt       time.Time
	ErrorCode      string
	// LastEventType and LastEventAt describe the last event read back from
	// the application for the tenant; empty until one is observed.
	LastEventType string
	LastEventAt   time.Time
	// Ready reports that the tenant has been synced into the application and
	// observed there: its last successful sync completed after observation
	// last restarted, and the observer has since caught up with the feed past
	// that completion. Whatever the sync changed has then been read back, as
	// far as the application has published it; an event held behind one of
	// its unsettled lower sequences may still arrive. A sync that changed
	// nothing needed no event.
	Ready bool
	// Drift reports a change the console did not make, observed after its
	// last successful sync: the application differs from the console until
	// the next sync succeeds.
	Drift bool
}

// StatusOf turns a recorded outcome and observation into a displayed status;
// a missing record is pending. progress is how far the application's observer
// has read, zero before it first caught up with the feed.
func StatusOf(app App, record TenantSync, found bool, observation TenantObservation, progress ObservationProgress) TenantAppStatus {
	status := TenantAppStatus{AppID: app.ID, AppName: app.Name, State: SyncPending, LastEventType: observation.LastEventType, LastEventAt: observation.LastEventAt}
	switch {
	case !found:
	case record.ErrorCode != "":
		status.State, status.ErrorCode, status.SyncedAt = SyncError, record.ErrorCode, record.SyncedAt
	case !record.SyncedAt.IsZero():
		status.State, status.SyncedAt = SyncSynced, record.SyncedAt
	}
	status.Ready = !record.CompletedAt.IsZero() && record.CompletedAt.After(progress.RestartedAt) && progress.Until.After(record.CompletedAt)
	status.Drift = !status.SyncedAt.IsZero() && !observation.ExternalAt.IsZero() && observation.ExternalAt.After(status.SyncedAt)
	return status
}

// TouchedTenants is one page of the console change feed reduced to the
// tenants it touched, in first-touch order.
type TouchedTenants struct {
	TenantIDs []string
	Next      int64
	HasMore   bool
}
