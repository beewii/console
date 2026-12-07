package domain

import (
	"errors"
	"strings"
	"time"
)

// AuditPageSize is one page of the platform journal.
const AuditPageSize = 50

// MaxAuditExport bounds one export of the platform journal. A filter that
// matches more rows returns ErrExportTooLarge rather than a truncated export.
const MaxAuditExport = 10000

// maxAuditPage keeps the offset of a page within an int on every platform.
const maxAuditPage = 1 << 20

// ErrExportTooLarge refuses an export whose filter matches more than
// MaxAuditExport records.
var ErrExportTooLarge = errors.New("platform audit export matches too many records")

// The subject types of the platform journal.
const (
	SubjectTenant         = "tenant"
	SubjectTenantDomain   = "tenant_domain"
	SubjectPlatformMember = "platform_member"
	SubjectPlatformRole   = "platform_role"
)

// AuditFilter selects records of the platform journal. Every field is
// optional. From and To bound OccurredAt as the half-open period [From, To).
type AuditFilter struct {
	ActorPrincipalID, Action string
	From, To                 time.Time
}

// Validate refuses an actor that is not a principal ID and an empty or
// inverted period.
func (f AuditFilter) Validate() error {
	if f.ActorPrincipalID != "" {
		if _, err := NormalizeID(f.ActorPrincipalID); err != nil {
			return &ValidationError{Field: "actor", Message: "must be a principal ID"}
		}
	}
	if !f.From.IsZero() && !f.To.IsZero() && !f.To.After(f.From) {
		return &ValidationError{Field: "period", Message: "must end after it starts"}
	}
	return nil
}

// AuditEvent is one record of the platform journal. The journal keeps
// identifiers only: Actor and SubjectName are read when the journal is, so
// they show the current address of the actor and the current name of the
// subject, a tenant's or a custom role's name or a member's address. Either
// is empty for a principal without an address or a subject since deleted. A
// plugin that ran a tenancy command is its actor URI,
// urn:console:actor:plugin:<name>.
// Unattributed means the record names no actor: the configuration acted, or
// the actor's principal is gone. SubjectGone means the subject no longer
// exists. SubjectID stays opaque: a domain is tenantID:hostname and a role
// permission roleID:permission.
type AuditEvent struct {
	Action, SubjectType, SubjectID string
	Actor, SubjectName             string
	Unattributed, SubjectGone      bool
	OccurredAt                     time.Time
}

// TenantID returns the tenant a tenant or domain record is about, or "".
func (e AuditEvent) TenantID() string {
	if e.SubjectType != SubjectTenant && e.SubjectType != SubjectTenantDomain {
		return ""
	}
	id, _, _ := strings.Cut(e.SubjectID, ":")
	return id
}

// Detail returns what a subject names after its colon: the hostname of a
// domain, or the permission of a role permission act.
func (e AuditEvent) Detail() string {
	_, detail, _ := strings.Cut(e.SubjectID, ":")
	return detail
}

// AuditPage is one page of the platform journal, newest first. More says
// whether an older page follows.
type AuditPage struct {
	Events []AuditEvent
	Page   int
	More   bool
}

// AuditActor is a principal who acted in the platform journal, with its
// current address.
type AuditActor struct{ PrincipalID, Email string }

// ClampAuditPage returns page within 1 and the last page an offset can reach.
func ClampAuditPage(page int) int {
	return min(max(page, 1), maxAuditPage)
}
