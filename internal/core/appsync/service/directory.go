// Package service reads the declared applications for the platform console.
package service

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/beewii/console/internal/core/appsync/domain"
	"github.com/beewii/console/internal/core/appsync/port/driven"
)

type Directory struct {
	apps    []domain.App
	reader  driven.AppReader
	timeout time.Duration
}

// NewDirectory serves apps in declaration order. Each application gets its own
// timeout budget for all of its reads.
func NewDirectory(apps []domain.App, reader driven.AppReader, timeout time.Duration) *Directory {
	return &Directory{apps: append([]domain.App(nil), apps...), reader: reader, timeout: timeout}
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
