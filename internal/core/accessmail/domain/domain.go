// Package domain defines one versioned delivery from the access-email outbox.
package domain

import (
	"errors"
	"time"
)

var ErrNotFound = errors.New("no access email is ready")

const (
	// MessageType tells an account that its access is ready.
	MessageType = "access_email.send.v1"
	// NoticeType tells a tenant's owners that the platform operator acted. It
	// carries no detail: the tenant journal holds the facts.
	NoticeType = "tenant_notice.send.v1"
	// PlatformAccessType tells a principal that the platform team gave it a
	// console grant. It names no tenant: TenantID, UserID and TenantName stay
	// empty, and PrincipalID is set.
	PlatformAccessType = "platform_access.send.v1"
)

type Message struct {
	ID, Type, TenantID, UserID, PrincipalID string
	Recipient, TenantName                   string
	Attempt                                 int
	CreatedAt                               time.Time
}
