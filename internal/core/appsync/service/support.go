package service

import (
	"context"
	"sync"

	"github.com/beewii/console/internal/core/appsync/domain"
)

// maxSupportOrganizations bounds the organizations a per-organization
// support read covers, so that a large tenant cannot exhaust the page's
// budget on one application.
const maxSupportOrganizations = 20

// Support reads one tenant's state in every declared application, in
// declaration order, each application concurrently within its own timeout
// budget. It reads the application's reachability, its representation of the
// tenant, its member count by status and the support reads it is declared
// with, never anything else; it never writes. One failing part carries its
// code without hiding the others.
func (d *Directory) Support(ctx context.Context, tenantID string) ([]domain.TenantSupport, error) {
	statuses, err := d.TenantStatuses(ctx, []string{tenantID})
	if err != nil {
		return nil, err
	}
	supports := make([]domain.TenantSupport, len(d.apps))
	var wg sync.WaitGroup
	for i, app := range d.apps {
		wg.Go(func() {
			appCtx, cancel := context.WithTimeout(ctx, d.timeout)
			defer cancel()
			supports[i] = d.support(appCtx, app, tenantID, statuses[tenantID][i])
		})
	}
	wg.Wait()
	return supports, nil
}

func (d *Directory) support(ctx context.Context, app domain.App, tenantID string, status domain.TenantAppStatus) domain.TenantSupport {
	support := domain.TenantSupport{App: app, State: d.read(ctx, app), Sync: status}
	if support.State.Status == domain.StatusUnreachable || support.State.Status == domain.StatusIncompatible {
		return support
	}
	tenant, found, err := d.reader.Tenant(ctx, app, tenantID)
	if err != nil {
		support.TenantCode = domain.CodeOf(err)
		return support
	}
	if !found {
		return support
	}
	support.Tenant, support.TenantFound = tenant, true

	members, err := d.list(ctx, app, domain.MemberStatusCollection(tenantID))
	if err != nil {
		support.MembersCode = domain.CodeOf(err)
	}
	for _, member := range members {
		if member.Representation["status"] == domain.ResourceActive {
			support.ActiveMembers++
		} else {
			support.SuspendedMembers++
		}
	}

	var organizations []domain.Resource
	var organizationsErr error
	organizationsRead := false
	for _, read := range app.SupportReads {
		if !read.PerOrganization() {
			rows, err := d.reader.Settings(ctx, app, read.Resolve(tenantID, ""), read.Fields)
			support.Settings = append(support.Settings, settingsView(read.Label, "", rows, err))
			continue
		}
		if !organizationsRead {
			organizations, organizationsErr = d.list(ctx, app, domain.OrganizationSlugCollection(tenantID))
			organizationsRead = true
		}
		if organizationsErr != nil {
			support.Settings = append(support.Settings, domain.SettingsView{Label: read.Label, Code: domain.CodeOf(organizationsErr)})
			continue
		}
		for i, organization := range organizations {
			if i == maxSupportOrganizations {
				support.Settings = append(support.Settings, domain.SettingsView{Label: read.Label, Code: "too_many_organizations"})
				break
			}
			rows, err := d.reader.Settings(ctx, app, read.Resolve(tenantID, organization.ID), read.Fields)
			support.Settings = append(support.Settings, settingsView(read.Label, organization.Representation["slug"], rows, err))
		}
	}
	return support
}

func settingsView(label, organization string, rows domain.SettingRows, err error) domain.SettingsView {
	view := domain.SettingsView{Label: label, Organization: organization, SettingRows: rows}
	if err != nil {
		view.Code = domain.CodeOf(err)
	}
	return view
}

func (d *Directory) list(ctx context.Context, app domain.App, collection domain.Collection) ([]domain.Resource, error) {
	return traverse(func(cursor string) (domain.ListPage, error) {
		return d.reader.ListPage(ctx, app, collection, cursor)
	})
}
