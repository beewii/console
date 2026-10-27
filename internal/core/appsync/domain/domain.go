// Package domain defines declared applications and their observed contract.
package domain

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// SupportedContract is the App Covenant contract line this console speaks.
// While the major version is 0, a minor change is breaking, so compatibility
// requires the same major and minor versions.
const SupportedContract = "0.1"

// App is an application declared in configuration.
type App struct {
	ID, Name        string
	ProvisioningURL string
	PublicURL       string
	HealthPath      string
	OwnershipPath   string
	// LaunchPath and SettingsLinks drive the launcher; see Launches.
	LaunchPath    string
	SettingsLinks []SettingsLink
	// SupportReads are the settings Directory.Support reads; see SupportRead.
	SupportReads []SupportRead
	// Bindings are the other applications this one calls; Plan writes it an
	// App Covenant service binding to each.
	Bindings []Binding
}

// Binding is a provider application another one calls. ServiceID is the
// provider's application ID, PublicURL its public origin, APIPath appended to
// its tenant host to form the endpoint, and Audience the aud its tokens
// require.
type Binding struct{ ServiceID, PublicURL, APIPath, Audience string }

// SettingsLink is a deep link into an application's settings. Path may
// contain {organization}, replaced by the organization slug.
type SettingsLink struct{ Label, Path string }

type Manifest struct {
	Name, Version, ContractVersion string
	Capabilities                   []string
}

// RequestError reports a failed call with a fixed code, never a URL, a
// response body or a credential. Status is the HTTP status, 0 when no
// response arrived. RetryAfter is the delay the application asked for.
type RequestError struct {
	Code       string
	Status     int
	RetryAfter time.Duration
}

func (e *RequestError) Error() string { return "application request failed: " + e.Code }

type Status string

const (
	StatusReachable    Status = "reachable"
	StatusUnhealthy    Status = "unhealthy"
	StatusIncompatible Status = "incompatible"
	StatusUnreachable  Status = "unreachable"
)

type Authority struct{ Family, Owner string }

// AppState is what one read of an application observed. Code explains a
// status other than reachable. Ownership is empty when the application
// declares no ownership path or the read failed (OwnershipCode).
type AppState struct {
	App           App
	Status        Status
	Code          string
	Manifest      Manifest
	Ownership     []Authority
	OwnershipCode string
}

// CompatibleContract reports whether a contract version belongs to
// SupportedContract. Versions look like MAJOR.MINOR.PATCH with an optional
// pre-release suffix.
func CompatibleContract(version string) bool {
	core, _, _ := strings.Cut(version, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if _, err := strconv.ParseUint(part, 10, 32); err != nil {
			return false
		}
	}
	return parts[0]+"."+parts[1] == SupportedContract
}

// CodeOf returns the fixed code of a RequestError, "unsupported_contract" for
// ErrIncompatible, or "request_failed" for any other error.
func CodeOf(err error) string {
	if errors.Is(err, ErrIncompatible) {
		return "unsupported_contract"
	}
	var requestErr *RequestError
	if errors.As(err, &requestErr) && requestErr.Code != "" {
		return requestErr.Code
	}
	return "request_failed"
}
