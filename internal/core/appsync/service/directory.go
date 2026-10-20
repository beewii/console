// Package service reads the declared applications for the platform console.
package service

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/beewii/console/internal/core/appsync/domain"
	"github.com/beewii/console/internal/core/appsync/port/driven"
)

type Directory struct {
	apps     []domain.App
	reader   driven.AppReader
	statuses driven.SyncStatusReader
	timeout  time.Duration
}

// NewDirectory serves apps in declaration order. Each application gets its own
// timeout budget for all of its reads.
func NewDirectory(apps []domain.App, reader driven.AppReader, statuses driven.SyncStatusReader, timeout time.Duration) *Directory {
	return &Directory{apps: append([]domain.App(nil), apps...), reader: reader, statuses: statuses, timeout: timeout}
}

// TenantStatuses returns, for each requested tenant, its sync status in every
// declared application, in declaration order. It reads only the console's
// own records, never the applications.
func (d *Directory) TenantStatuses(ctx context.Context, tenantIDs []string) (map[string][]domain.TenantAppStatus, error) {
	records, err := d.statuses.TenantSyncs(ctx, tenantIDs)
	if err != nil {
		return nil, fmt.Errorf("read tenant sync status: %w", err)
	}
	observations, err := d.statuses.TenantObservations(ctx, tenantIDs)
	if err != nil {
		return nil, fmt.Errorf("read tenant observations: %w", err)
	}
	observedUntil, err := d.statuses.ObservedUntil(ctx)
	if err != nil {
		return nil, fmt.Errorf("read observation progress: %w", err)
	}
	type key struct{ app, tenant string }
	byKey := make(map[key]domain.TenantSync, len(records))
	for _, record := range records {
		byKey[key{record.AppID, record.TenantID}] = record
	}
	observed := make(map[key]domain.TenantObservation, len(observations))
	for _, observation := range observations {
		observed[key{observation.AppID, observation.TenantID}] = observation
	}
	result := make(map[string][]domain.TenantAppStatus, len(tenantIDs))
	for _, tenantID := range tenantIDs {
		statuses := make([]domain.TenantAppStatus, 0, len(d.apps))
		for _, app := range d.apps {
			record, found := byKey[key{app.ID, tenantID}]
			statuses = append(statuses, domain.StatusOf(app, record, found, observed[key{app.ID, tenantID}], observedUntil[app.ID]))
		}
		result[tenantID] = statuses
	}
	return result, nil
}

// Overview reads every application concurrently. It never fails as a whole:
// an application that cannot be read is reported as such.
func (d *Directory) Overview(ctx context.Context) []domain.AppState {
	states := make([]domain.AppState, len(d.apps))
	var wg sync.WaitGroup
	for i, app := range d.apps {
		wg.Go(func() {
			appCtx, cancel := context.WithTimeout(ctx, d.timeout)
			defer cancel()
			states[i] = d.read(appCtx, app)
		})
	}
	wg.Wait()
	return states
}

func (d *Directory) read(ctx context.Context, app domain.App) domain.AppState {
	state := domain.AppState{App: app}
	manifest, err := d.reader.Manifest(ctx, app)
	if err != nil {
		state.Status, state.Code = domain.StatusUnreachable, domain.CodeOf(err)
		return state
	}
	state.Manifest = manifest
	if !domain.CompatibleContract(manifest.ContractVersion) {
		state.Status, state.Code = domain.StatusIncompatible, "unsupported_contract"
		return state
	}
	state.Status = domain.StatusReachable
	if app.HealthPath != "" {
		if err := d.reader.Health(ctx, app); err != nil {
			state.Status, state.Code = domain.StatusUnhealthy, domain.CodeOf(err)
		}
	}
	if app.OwnershipPath != "" {
		ownership, err := d.reader.Ownership(ctx, app)
		if err != nil {
			state.OwnershipCode = domain.CodeOf(err)
			return state
		}
		for family, owner := range ownership {
			state.Ownership = append(state.Ownership, domain.Authority{Family: family, Owner: owner})
		}
		sort.Slice(state.Ownership, func(i, j int) bool { return state.Ownership[i].Family < state.Ownership[j].Family })
	}
	return state
}

// Launches returns the launcher cards of one organization from the console's
// own sync records; it never calls the applications.
func (d *Directory) Launches(ctx context.Context, tenantID, tenantSlug, organizationSlug string, withSettings bool) ([]domain.Launch, error) {
	statuses, err := d.TenantStatuses(ctx, []string{tenantID})
	if err != nil {
		return nil, err
	}
	return domain.Launches(d.apps, statuses[tenantID], tenantSlug, organizationSlug, withSettings), nil
}
