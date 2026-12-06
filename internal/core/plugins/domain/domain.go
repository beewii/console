// Package domain defines the offer of tenant plugins and their activation per
// tenant.
package domain

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	ErrNotFound = errors.New("plugin record not found")
	// ErrNotOffered refuses to enable a plugin the platform does not offer to
	// the tenant.
	ErrNotOffered = errors.New("plugin is not offered to this tenant")
	// ErrStale means the offer changed since the revision the act was based on.
	ErrStale = errors.New("plugin offer changed meanwhile")
	// ErrDeleted refuses an owner act on a tenant pending deletion.
	ErrDeleted = errors.New("tenant is pending deletion")
	// ErrHookFailed wraps the failure of a lifecycle hook that cancels an act.
	ErrHookFailed = errors.New("plugin lifecycle hook failed")
)

type ValidationError struct{ Field, Message string }

func (e *ValidationError) Error() string { return fmt.Sprintf("%s: %s", e.Field, e.Message) }

// Audience is who an offer reaches.
type Audience string

const (
	// AudienceNone offers the plugin to no tenant. An offer withdrawn keeps
	// its revision, so a form shown before the plugin was first offered never
	// applies after a withdrawal.
	AudienceNone   Audience = "none"
	AudienceAll    Audience = "all"
	AudienceListed Audience = "listed"
)

// Offer is how the platform offers a tenant plugin. Revision is 0 for a
// plugin never offered, and grows by one with every change.
type Offer struct {
	Plugin   string
	Audience Audience
	// Tenants are the tenant IDs of a listed offer, sorted.
	Tenants  []string
	Revision int64
}

// Covers reports whether the offer reaches tenantID.
func (o Offer) Covers(tenantID string) bool {
	switch o.Audience {
	case AudienceAll:
		return true
	case AudienceListed:
		return slices.Contains(o.Tenants, tenantID)
	}
	return false
}

var (
	pluginNamePattern = regexp.MustCompile(`^[a-z](?:-?[a-z0-9])*$`)
	tenantIDPattern   = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// NormalizePluginName checks a plugin name: at most 63 lower-case letters,
// digits and single hyphens, starting with a letter, as the plugin host
// accepts it.
func NormalizePluginName(name string) (string, error) {
	if len(name) > 63 || !pluginNamePattern.MatchString(name) {
		return "", &ValidationError{Field: "plugin", Message: "must be a plugin name"}
	}
	return name, nil
}

// NormalizeTenantID returns a tenant ID as a lower-case UUID.
func NormalizeTenantID(id string) (string, error) {
	id = strings.ToLower(strings.TrimSpace(id))
	if !tenantIDPattern.MatchString(id) {
		return "", &ValidationError{Field: "tenant", Message: "must be a UUID"}
	}
	return id, nil
}

// NormalizeOffer checks an offer and sorts its tenants without duplicates. A
// listed offer names at least one tenant; the others name none.
func NormalizeOffer(offer Offer) (Offer, error) {
	name, err := NormalizePluginName(offer.Plugin)
	if err != nil {
		return Offer{}, err
	}
	offer.Plugin = name
	if offer.Revision < 0 {
		return Offer{}, &ValidationError{Field: "revision", Message: "must not be negative"}
	}
	tenants := make([]string, 0, len(offer.Tenants))
	for _, raw := range offer.Tenants {
		id, err := NormalizeTenantID(raw)
		if err != nil {
			return Offer{}, err
		}
		tenants = append(tenants, id)
	}
	slices.Sort(tenants)
	tenants = slices.Compact(tenants)
	switch offer.Audience {
	case AudienceNone, AudienceAll:
		if len(tenants) > 0 {
			return Offer{}, &ValidationError{Field: "tenants", Message: "must be empty unless the offer lists tenants"}
		}
		tenants = nil
	case AudienceListed:
		if len(tenants) == 0 {
			return Offer{}, &ValidationError{Field: "tenants", Message: "must name at least one tenant"}
		}
	default:
		return Offer{}, &ValidationError{Field: "audience", Message: "must be none, all or listed"}
	}
	offer.Tenants = tenants
	return offer, nil
}
