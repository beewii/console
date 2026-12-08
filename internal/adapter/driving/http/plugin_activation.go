package httpadapter

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	pluginsdomain "github.com/beewii/console/internal/core/plugins/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/beewii/console/pkg/pluginsdk"
)

// pluginEnabled reports whether the tenant enabled a tenant plugin, as
// committed. Without activations, or without a tenant, every tenant plugin
// is off.
func (h *handler) pluginEnabled(ctx context.Context, tenantID, plugin string) (bool, error) {
	enabled, err := h.enabledPlugins(ctx, tenantID)
	return enabled[plugin], err
}

// enabledPlugins is the set of tenant plugins the tenant enabled.
func (h *handler) enabledPlugins(ctx context.Context, tenantID string) (map[string]bool, error) {
	if h.pluginActivation == nil || tenantID == "" {
		return nil, nil
	}
	names, err := h.pluginActivation.Enabled(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	enabled := make(map[string]bool, len(names))
	for _, name := range names {
		enabled[name] = true
	}
	return enabled, nil
}

// tenantPlugins are the loaded tenant plugins: a platform plugin stays
// invisible to every tenant role.
func (h *handler) tenantPlugins() []PluginInfo {
	if h.plugins == nil {
		return nil
	}
	var tenant []PluginInfo
	for _, plugin := range h.plugins.List() {
		if plugin.Manifest.Scope == pluginsdk.ScopeTenant {
			tenant = append(tenant, plugin)
		}
	}
	return tenant
}

// adminPluginsState is the Plugins page of the tenant console.
type adminPluginsState struct {
	Rows []pluginRow
	// Notice names the plugin an act succeeded on; Error the refusal of the
	// last act.
	Notice, NoticeTitle, Error string
}

// adminPlugins lists the loaded tenant plugins the platform offers to the
// tenant, each with its state and, when it is on, the link to its console.
func (h *handler) adminPlugins(w http.ResponseWriter, r *http.Request) {
	state, err := h.adminPluginsPage(r)
	if err != nil {
		h.tenancyFailure(w, r, "read tenant plugins", err)
		return
	}
	// A notice names a known act on a listed plugin, else none shows.
	if notice := r.URL.Query().Get("notice"); notice == "enabled" || notice == "disabled" {
		for _, row := range state.Rows {
			if row.Name == r.URL.Query().Get("plugin") {
				state.Notice, state.NoticeTitle = notice, row.Title
			}
		}
	}
	h.renderAdminPlugins(w, r, http.StatusOK, state)
}

func (h *handler) adminPluginsPage(r *http.Request) (adminPluginsState, error) {
	ctx, tenantID := r.Context(), tenantFromRequest(r).ID
	var offered []string
	if h.pluginActivation != nil {
		var err error
		if offered, err = h.pluginActivation.OfferedTo(ctx, tenantID); err != nil {
			return adminPluginsState{}, err
		}
	}
	enabled, err := h.enabledPlugins(ctx, tenantID)
	if err != nil {
		return adminPluginsState{}, err
	}
	var listed, open []PluginInfo
	for _, plugin := range h.tenantPlugins() {
		if !slices.Contains(offered, plugin.Name) {
			continue
		}
		listed = append(listed, plugin)
		if enabled[plugin.Name] {
			open = append(open, plugin)
		}
	}
	links := h.pluginConsoleLinks(r, open, "/plugins/", pluginsdk.RouteHostTenant, tenantRoles(r))
	var state adminPluginsState
	for _, plugin := range listed {
		state.Rows = append(state.Rows, pluginRow{Name: plugin.Name, Version: plugin.Version, Title: pluginTitle(plugin), Description: plugin.Description, HasUI: plugin.HasUI, Enabled: enabled[plugin.Name], Link: links[plugin.Name]})
	}
	return state, nil
}

func (h *handler) renderAdminPlugins(w http.ResponseWriter, r *http.Request, status int, state adminPluginsState) {
	title := t(r.Context(), "nav.plugins")
	shell := h.userShell(r, "plugins", title, ui.Crumb{Label: t(r.Context(), "nav.group.workspace")}, ui.Crumb{Label: title})
	h.renderUser(w, r, status, shell, adminPluginsMain(state))
}

// adminSetPlugin turns a plugin offered to the tenant on or off, for the
// tenant owner asking. OnEnable may refuse, which keeps the plugin off.
func (h *handler) adminSetPlugin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse plugin form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	name, action := r.PostFormValue("plugin"), r.PostFormValue("action")
	if !slices.ContainsFunc(h.tenantPlugins(), func(plugin PluginInfo) bool { return plugin.Name == name }) {
		h.notFound(w, r)
		return
	}
	actor := actorFromRequest(r)
	// A plugin neither offered to the tenant nor on for it is the 404 of an
	// unknown one, so the form tells no tenant which plugins are installed.
	if known, err := h.pluginKnownToTenant(r.Context(), actor.TenantID, name); err != nil || !known {
		if err != nil {
			h.tenancyFailure(w, r, "read tenant plugins", err)
			return
		}
		h.notFound(w, r)
		return
	}
	var err error
	switch action {
	case "enable":
		err = h.pluginActivation.Enable(r.Context(), actor.TenantID, name, actor.UserID)
	case "disable":
		err = h.pluginActivation.Disable(r.Context(), actor.TenantID, name, actor.UserID)
	default:
		h.tenancyFailure(w, r, "parse plugin form", &tenantdomain.ValidationError{Field: "action", Message: "must be enable or disable"})
		return
	}
	var validation *pluginsdomain.ValidationError
	switch {
	case err == nil:
		http.Redirect(w, r, "/admin/plugins?"+url.Values{"notice": {action + "d"}, "plugin": {name}}.Encode(), http.StatusSeeOther)
	case errors.Is(err, pluginsdomain.ErrNotOffered), errors.Is(err, pluginsdomain.ErrNotFound):
		h.notFound(w, r)
	case errors.Is(err, pluginsdomain.ErrDeleted):
		h.renderPageOrFragment(w, r, http.StatusConflict, refusedPage(), refusedMain())
	case errors.As(err, &validation):
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
	case errors.Is(err, pluginsdomain.ErrHookFailed):
		h.logger.WarnContext(r.Context(), "plugin refused to be enabled", "plugin", name, "error", err)
		state, readErr := h.adminPluginsPage(r)
		if readErr != nil {
			h.tenancyFailure(w, r, "read tenant plugins", readErr)
			return
		}
		for _, row := range state.Rows {
			if row.Name == name {
				state.Error = t(r.Context(), "plugins.enable_refused", row.Title)
			}
		}
		h.renderAdminPlugins(w, r, http.StatusBadGateway, state)
	default:
		h.tenancyFailure(w, r, "set tenant plugin", err)
	}
}

// platformPluginsState is the Plugins page of the platform console.
type platformPluginsState struct {
	Plugins []PluginInfo
	Links   map[string]ui.PluginLink
	// Offers, by plugin name, and the tenants an offer may list, shown when
	// the viewer may offer tenant plugins.
	Offers  map[string]pluginsdomain.Offer
	Tenants []platformdomain.Tenant
	Offer   bool
	// Events is the delivery of the change feed by plugin name, when
	// EventsRead.
	Events     map[string]PluginEventStatus
	EventsRead bool
	// Notice reports a saved offer; Error and ErrorPlugin the refusal of the
	// last one.
	Notice, Error, ErrorPlugin string
}

// platformPlugins lists every plugin with its manifest for the platform
// administrator and, for one who may offer them, the offer of each tenant
// plugin.
func (h *handler) platformPlugins(w http.ResponseWriter, r *http.Request) {
	state, err := h.platformPluginsPage(r)
	if err != nil {
		h.platformFailure(w, r, "read plugin offers", err)
		return
	}
	if r.URL.Query().Get("notice") == "offer-saved" {
		state.Notice = "offer-saved"
	}
	h.renderPlatformPlugins(w, r, http.StatusOK, state)
}

func (h *handler) platformPluginsPage(r *http.Request) (platformPluginsState, error) {
	var state platformPluginsState
	var platform []PluginInfo
	if h.plugins != nil {
		state.Plugins = h.plugins.List()
		for _, plugin := range state.Plugins {
			if plugin.Manifest.Scope == pluginsdk.ScopePlatform {
				platform = append(platform, plugin)
			}
		}
	}
	state.Links = h.pluginConsoleLinks(r, platform, "/platform/plugins/", pluginsdk.RouteHostBase, []string{pluginsdk.RolePlatformAdmin})
	// A status that cannot be read is left out: the page still lists the
	// plugins and their offers.
	if h.pluginEvents != nil {
		if statuses, err := h.pluginEvents.EventStatus(r.Context()); err != nil {
			h.logger.ErrorContext(r.Context(), "read plugin event delivery", "error", err)
		} else {
			state.Events, state.EventsRead = map[string]PluginEventStatus{}, true
			for _, status := range statuses {
				state.Events[status.Plugin] = status
			}
		}
	}
	if h.plugins == nil || h.pluginActivation == nil || h.platform == nil || !h.platformCan(r, platformdomain.PermissionPluginsOffer) {
		return state, nil
	}
	offers, err := h.pluginActivation.Offers(r.Context())
	if err != nil {
		return platformPluginsState{}, err
	}
	state.Offers = map[string]pluginsdomain.Offer{}
	for _, offer := range offers {
		state.Offers[offer.Plugin] = offer
	}
	if state.Tenants, err = h.platform.ListTenants(r.Context(), h.platformActor(r)); err != nil {
		return platformPluginsState{}, err
	}
	state.Offer = true
	return state, nil
}

func (h *handler) renderPlatformPlugins(w http.ResponseWriter, r *http.Request, status int, state platformPluginsState) {
	title := t(r.Context(), "platform.plugins.title")
	h.renderPlatform(w, r, status, h.platformShell(r, "plugins", title, ui.Crumb{Label: title}), platformPluginsMain(state))
}

// platformOfferPlugin replaces the offer of a loaded tenant plugin when the
// form shows its current revision; a change made meanwhile is a 409 with
// the current offer.
func (h *handler) platformOfferPlugin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.platformFailure(w, r, "parse plugin offer", &platformdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	name := r.PostFormValue("plugin")
	if !slices.ContainsFunc(h.tenantPlugins(), func(plugin PluginInfo) bool { return plugin.Name == name }) {
		h.notFound(w, r)
		return
	}
	revision, err := strconv.ParseInt(r.PostFormValue("revision"), 10, 64)
	if err != nil {
		h.platformFailure(w, r, "parse plugin offer", &platformdomain.ValidationError{Field: "revision", Message: "must be an integer"})
		return
	}
	offer := pluginsdomain.Offer{Plugin: name, Audience: pluginsdomain.Audience(r.PostFormValue("audience")), Revision: revision}
	if offer.Audience == pluginsdomain.AudienceListed {
		offer.Tenants = r.PostForm["tenant"]
	}
	err = h.pluginActivation.Offer(r.Context(), offer)
	var validation *pluginsdomain.ValidationError
	status, message := 0, ""
	switch {
	case err == nil:
		http.Redirect(w, r, "/platform/plugins?notice=offer-saved", http.StatusSeeOther)
		return
	case errors.Is(err, pluginsdomain.ErrStale):
		status, message = http.StatusConflict, t(r.Context(), "platform.plugins.offer.stale")
	case errors.As(err, &validation) && validation.Field == "tenants", errors.Is(err, pluginsdomain.ErrNotFound):
		status, message = http.StatusUnprocessableEntity, t(r.Context(), "platform.plugins.offer.choose_tenants")
	case errors.As(err, &validation):
		h.platformFailure(w, r, "offer plugin", &platformdomain.ValidationError{Field: validation.Field, Message: validation.Message})
		return
	default:
		h.platformFailure(w, r, "offer plugin", err)
		return
	}
	state, readErr := h.platformPluginsPage(r)
	if readErr != nil {
		h.platformFailure(w, r, "read plugin offers", readErr)
		return
	}
	state.Error, state.ErrorPlugin = message, name
	h.renderPlatformPlugins(w, r, status, state)
}

// offerOrNone is the stored offer of plugin, or the offer to no tenant at
// revision 0 of a plugin never offered.
func offerOrNone(offers map[string]pluginsdomain.Offer, plugin string) pluginsdomain.Offer {
	if offer, ok := offers[plugin]; ok {
		return offer
	}
	return pluginsdomain.Offer{Plugin: plugin, Audience: pluginsdomain.AudienceNone}
}

// audienceKey is the message key naming an offer audience.
func audienceKey(audience pluginsdomain.Audience) string {
	switch audience {
	case pluginsdomain.AudienceAll:
		return "platform.plugins.offer.audience_all"
	case pluginsdomain.AudienceListed:
		return "platform.plugins.offer.audience_listed"
	}
	return "platform.plugins.offer.audience_none"
}

// pluginKnownToTenant reports whether the platform offers plugin to the
// tenant or the tenant still has it on.
func (h *handler) pluginKnownToTenant(ctx context.Context, tenantID, plugin string) (bool, error) {
	offered, err := h.pluginActivation.OfferedTo(ctx, tenantID)
	if err != nil {
		return false, err
	}
	enabled, err := h.enabledPlugins(ctx, tenantID)
	if err != nil {
		return false, err
	}
	return slices.Contains(offered, plugin) || enabled[plugin], nil
}

// listedTenants is the set of tenants a listed offer names.
func listedTenants(offer pluginsdomain.Offer) map[string]bool {
	listed := make(map[string]bool, len(offer.Tenants))
	for _, tenant := range offer.Tenants {
		listed[tenant] = true
	}
	return listed
}
