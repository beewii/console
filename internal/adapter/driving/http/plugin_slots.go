package httpadapter

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/beewii/console/pkg/pluginsdk"
)

// pluginBlock is the HTML a plugin rendered into a slot of a host page.
type pluginBlock struct {
	Plugin string
	HTML   string
}

// pluginSlots renders slot for the tenant and the visitor of r: every tenant
// plugin the tenant enabled that declares the slot, when roles are granted
// its permission or it names none. The plugins render concurrently under the
// slot timeout, and a failure, a timeout or an empty answer leaves its block
// out, so the page never waits longer nor fails for a plugin. Blocks come in
// plugin name order. organizationSlug names the organization of the page,
// if any.
func (h *handler) pluginSlots(r *http.Request, slot string, roles []string, organizationSlug string) []pluginBlock {
	if h.plugins == nil || h.pluginActivation == nil {
		return nil
	}
	ctx, tenantID := r.Context(), tenantFromRequest(r).ID
	enabled, err := h.pluginActivation.Enabled(ctx, tenantID)
	if err != nil {
		h.logger.ErrorContext(ctx, "read enabled plugins for a slot", "slot", slot, "error", err)
		return nil
	}
	type candidate struct {
		name        string
		permissions []string
	}
	var candidates []candidate
	for _, plugin := range h.plugins.List() {
		index := slices.IndexFunc(plugin.Manifest.Slots, func(declared pluginsdk.Slot) bool { return declared.Name == slot })
		if plugin.Manifest.Scope != pluginsdk.ScopeTenant || index < 0 || !slices.Contains(enabled, plugin.Name) {
			continue
		}
		permissions, err := h.grantedPermissions(ctx, plugin.Name, roles, plugin.Manifest.Permissions)
		if err != nil {
			h.logger.ErrorContext(ctx, "read plugin grants for a slot", "plugin", plugin.Name, "slot", slot, "error", err)
			continue
		}
		if required := plugin.Manifest.Slots[index].Permission; required != "" && !slices.Contains(permissions, required) {
			continue
		}
		candidates = append(candidates, candidate{plugin.Name, permissions})
	}
	if len(candidates) == 0 {
		return nil
	}
	slices.SortFunc(candidates, func(a, b candidate) int { return strings.Compare(a.name, b.name) })
	ctx, cancel := context.WithTimeout(ctx, h.pluginSlotTimeout)
	defer cancel()
	request := pluginsdk.SlotRequest{Slot: slot, TenantID: tenantID, UserID: identityFromRequest(r).ID, OrganizationSlug: organizationSlug, Locale: lang(ctx)}
	rendered := make([]string, len(candidates))
	var renders sync.WaitGroup
	for index, plugin := range candidates {
		renders.Go(func() {
			request := request
			request.Permissions = plugin.permissions
			html, err := h.plugins.RenderSlot(ctx, plugin.name, request)
			switch {
			case err == nil:
				rendered[index] = html
			case !errors.Is(err, ErrPluginNotFound):
				h.logger.WarnContext(ctx, "plugin slot not rendered", "plugin", plugin.name, "slot", slot, "error", err)
			}
		})
	}
	renders.Wait()
	var blocks []pluginBlock
	for index, plugin := range candidates {
		if strings.TrimSpace(rendered[index]) != "" {
			blocks = append(blocks, pluginBlock{Plugin: plugin.name, HTML: rendered[index]})
		}
	}
	return blocks
}
