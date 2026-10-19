// Package driven declares how the directory reads a declared application.
package driven

import (
	"context"

	"github.com/beewii/console/internal/core/appsync/domain"
)

// AppReader reads App Covenant metadata from an application. Failures are
// *domain.RequestError values carrying a fixed code.
type AppReader interface {
	Manifest(context.Context, domain.App) (domain.Manifest, error)
	// Health succeeds when the application answers its health path.
	Health(context.Context, domain.App) error
	// Ownership maps each resource family to its write authority.
	Ownership(context.Context, domain.App) (map[string]string, error)
}
