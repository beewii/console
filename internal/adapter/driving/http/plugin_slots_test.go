package httpadapter

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/beewii/console/pkg/pluginsdk"
)

// slotPlugins declare the console overview slot: alpha and beta for every
// visitor, gamma behind a permission nobody holds, delta as a platform
// plugin and epsilon, which the tenant has not enabled.
func slotPlugins() *fakePluginHost {
	overview := []pluginsdk.Slot{{Name: pluginsdk.SlotTenantConsoleOverview}}
	return &fakePluginHost{plugins: []PluginInfo{
		{Name: "beta", Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopeTenant, Slots: overview}},
		{Name: "alpha", Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopeTenant, Slots: overview}},
		{Name: "gamma", Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopeTenant, Permissions: []pluginsdk.Permission{{Key: "gamma.read", DefaultRoles: []string{pluginsdk.RoleTenantOwner}}}, Slots: []pluginsdk.Slot{{Name: pluginsdk.SlotTenantConsoleOverview, Permission: "gamma.read"}}}},
		{Name: "delta", Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopePlatform, Slots: overview}},
		{Name: "epsilon", Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopeTenant, Slots: overview}},
		{Name: "zeta", Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopeTenant, Slots: []pluginsdk.Slot{{Name: pluginsdk.SlotTenantHome}}}},
	}}
}

func slotHandler(t *testing.T, plugins *fakePluginHost, tenancy *fakeTenancy, auth *fakeAuth, grants *fakePluginGrants) http.Handler {
	t.Helper()
	activation := newFakeActivation()
	activation.set(httpTenantID, "alpha", "beta", "gamma", "delta", "zeta")
	options := pluginHandlerOptions(auth, tenancy, plugins, grants, true)
	options.PluginActivation = activation
	options.PluginSlotTimeout = 200 * time.Millisecond
	return NewHandler(options)
}

// The overview renders the eligible plugins together under one deadline:
// alpha answers only once beta has started, and beta never answers, so a
// page rendered one plugin after the other would show neither.
func TestConsoleOverviewRendersPluginSlotsConcurrently(t *testing.T) {
	plugins := slotPlugins()
	plugins.slot = func(ctx context.Context, name string, request pluginsdk.SlotRequest) (string, error) {
		switch name {
		case "alpha":
			for {
				if names, _ := plugins.renderedSlots(); slices.Contains(names, "beta") {
					return `<p class="alpha">alpha ` + request.TenantID + `</p>`, nil
				}
				select {
				case <-ctx.Done():
					return "", ctx.Err()
				case <-time.After(time.Millisecond):
				}
			}
		case "beta":
			<-ctx.Done()
			return "<p>late</p>", ctx.Err()
		}
		return "", errors.New("unexpected plugin " + name)
	}
	auth, tenancy := ownerFakes()
	handler := slotHandler(t, plugins, tenancy, auth, defaultGrants())
	for _, fragment := range []bool{false, true} {
		started := time.Now()
		response := serve(handler, pluginRequest(http.MethodGet, "/admin", nil, fragment))
		if response.Code != http.StatusOK || time.Since(started) > 2*time.Second {
			t.Fatalf("fragment=%v: status %d after %s", fragment, response.Code, time.Since(started))
		}
		assertDocumentShape(t, response, fragment)
		body := response.Body.String()
		if !strings.Contains(body, `data-plugin-slot="tenant.console.overview"`) || !strings.Contains(body, `<div data-plugin="alpha"><p class="alpha">alpha `+httpTenantID+`</p></div>`) {
			t.Fatalf("fragment=%v: no alpha block:\n%s", fragment, body)
		}
		if strings.Contains(body, "<p>late</p>") || strings.Contains(body, `data-plugin="beta"`) {
			t.Fatalf("fragment=%v: the timed-out slot rendered", fragment)
		}
	}
	names, requests := plugins.renderedSlots()
	slices.Sort(names)
	if !slices.Equal(slices.Compact(names), []string{"alpha", "beta"}) {
		t.Fatalf("slots asked of %v", names)
	}
	for _, request := range requests {
		if request.Slot != pluginsdk.SlotTenantConsoleOverview || request.TenantID != httpTenantID || request.UserID != httpUserID || request.OrganizationSlug != "" || request.Locale != "en" {
			t.Fatalf("slot request = %+v", request)
		}
	}
}

func TestConsoleOverviewWithoutPluginSlots(t *testing.T) {
	plugins := slotPlugins()
	plugins.slot = func(context.Context, string, pluginsdk.SlotRequest) (string, error) { return "  ", nil }
	auth, tenancy := ownerFakes()
	body := serve(slotHandler(t, plugins, tenancy, auth, defaultGrants()), pluginRequest(http.MethodGet, "/admin", nil, false)).Body.String()
	if strings.Contains(body, "data-plugin-slot") {
		t.Fatal("empty answers rendered a slot")
	}
	// The activations cannot be read: the page renders without slots.
	activation := newFakeActivation()
	activation.readErr = errors.New("database down")
	options := pluginHandlerOptions(auth, tenancy, plugins, defaultGrants(), true)
	options.PluginActivation = activation
	if response := serve(NewHandler(options), pluginRequest(http.MethodGet, "/admin", nil, false)); response.Code != http.StatusOK {
		t.Fatalf("status %d without activations", response.Code)
	}
	if names, _ := plugins.renderedSlots(); slices.Contains(names, "gamma") || slices.Contains(names, "delta") || slices.Contains(names, "epsilon") {
		t.Fatalf("slots asked of %v", names)
	}
}

// The home names the organization, and grants its role, only when the
// visitor belongs to a single one.
func TestHomeRendersTheSlotOfTheVisitorsOrganization(t *testing.T) {
	plugins := &fakePluginHost{plugins: []PluginInfo{{Name: "zeta", Manifest: pluginsdk.Manifest{
		Scope:       pluginsdk.ScopeTenant,
		Permissions: []pluginsdk.Permission{{Key: "zeta.use", DefaultRoles: []string{pluginsdk.RoleOrganizationMember}}},
		Slots:       []pluginsdk.Slot{{Name: pluginsdk.SlotTenantHome, Permission: "zeta.use"}},
	}}}}
	plugins.slot = func(_ context.Context, _ string, request pluginsdk.SlotRequest) (string, error) {
		return "<p>zeta " + request.OrganizationSlug + " " + strings.Join(request.Permissions, ",") + "</p>", nil
	}
	grants := &fakePluginGrants{grants: map[string][]string{"organization:member": {"zeta.use"}}}
	auth, tenancy := defaultFakes()
	auth.identity.TenantRole = "member"
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	handler := slotHandler(t, plugins, tenancy, auth, grants)
	for _, fragment := range []bool{false, true} {
		response := serve(handler, pluginRequest(http.MethodGet, "/", nil, fragment))
		assertDocumentShape(t, response, fragment)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `data-plugin-slot="tenant.home"`) || !strings.Contains(response.Body.String(), "<p>zeta main zeta.use</p>") {
			t.Fatalf("fragment=%v: status %d\n%s", fragment, response.Code, response.Body)
		}
	}
	tenancy.organizations = append(tenancy.organizations, tenantdomain.Organization{ID: "00000000-0000-0000-0000-000000000103", TenantID: httpTenantID, Slug: "other", Name: "Other", Status: tenantdomain.StatusActive})
	before, _ := plugins.renderedSlots()
	if body := serve(handler, pluginRequest(http.MethodGet, "/", nil, false)).Body.String(); strings.Contains(body, "data-plugin-slot") {
		t.Fatal("two organizations granted an organization permission")
	}
	if after, _ := plugins.renderedSlots(); len(after) != len(before) {
		t.Fatal("a slot without its permission reached the plugin")
	}
}

// blockingActivation answers a read bounded by a deadline, the slots' one,
// only once its context ends; the shell reads as usual.
type blockingActivation struct {
	*fakePluginActivation
}

func (a blockingActivation) Enabled(ctx context.Context, tenantID string) ([]string, error) {
	if _, bounded := ctx.Deadline(); !bounded {
		return a.fakePluginActivation.Enabled(ctx, tenantID)
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// The slot timeout bounds the eligibility reads too: a stuck activation read
// leaves the slots empty and the page renders.
func TestPluginSlotTimeoutBoundsTheActivationRead(t *testing.T) {
	auth, tenancy := ownerFakes()
	plugins := slotPlugins()
	plugins.slot = func(context.Context, string, pluginsdk.SlotRequest) (string, error) { return "<p>rendered</p>", nil }
	activation := newFakeActivation()
	activation.set(httpTenantID, "alpha", "beta")
	options := pluginHandlerOptions(auth, tenancy, plugins, defaultGrants(), true)
	options.PluginActivation = blockingActivation{activation}
	options.PluginSlotTimeout = 100 * time.Millisecond
	started := time.Now()
	response := serve(NewHandler(options), pluginRequest(http.MethodGet, "/admin", nil, false))
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), "data-plugin-slot") || time.Since(started) > 2*time.Second {
		t.Fatalf("status %d after %s", response.Code, time.Since(started))
	}
	if names, _ := plugins.renderedSlots(); len(names) != 0 {
		t.Fatalf("slots asked of %v without an activation read", names)
	}
}
