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
// its permission or it names none, counted against the permissions its live
// process declares. The plugins render concurrently, and the slot timeout
// bounds the whole: the activations, the grants and the renders. A failure,
// a timeout or an empty answer leaves its block out, so the page never waits
// longer nor fails for a plugin. Blocks come in plugin name order.
// organizationSlug names the organization of the page, if any.
func (h *handler) pluginSlots(r *http.Request, slot string, roles []string, organizationSlug string) []pluginBlock {
	if h.plugins == nil || h.pluginActivation == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), h.pluginSlotTimeout)
	defer cancel()
	tenantID := tenantFromRequest(r).ID
	enabled, err := h.pluginActivation.Enabled(ctx, tenantID)
	if err != nil {
		h.logger.ErrorContext(ctx, "read enabled plugins for a slot", "slot", slot, "error", err)
		return nil
	}
	var candidates []string
	for _, plugin := range h.plugins.List() {
		if plugin.Manifest.Scope == pluginsdk.ScopeTenant && slices.Contains(enabled, plugin.Name) && slices.ContainsFunc(plugin.Manifest.Slots, func(declared pluginsdk.Slot) bool { return declared.Name == slot }) {
			candidates = append(candidates, plugin.Name)
		}
	}
	slices.Sort(candidates)
	request := pluginsdk.SlotRequest{Slot: slot, TenantID: tenantID, UserID: identityFromRequest(r).ID, OrganizationSlug: organizationSlug, Locale: lang(ctx)}
	rendered := make([]string, len(candidates))
	var renders sync.WaitGroup
	for index, plugin := range candidates {
		renders.Go(func() {
			html, err := h.plugins.RenderSlot(ctx, plugin, request, func(declared []pluginsdk.Permission) ([]string, error) {
				return h.grantedPermissions(ctx, plugin, roles, declared)
			})
			switch {
			case err == nil:
				rendered[index] = html
			case !errors.Is(err, ErrPluginNotFound):
				h.logger.WarnContext(ctx, "plugin slot not rendered", "plugin", plugin, "slot", slot, "error", err)
			}
		})
	}
	renders.Wait()
	var blocks []pluginBlock
	for index, plugin := range candidates {
		if strings.TrimSpace(rendered[index]) != "" {
			blocks = append(blocks, pluginBlock{Plugin: plugin, HTML: rendered[index]})
		}
	}
	return blocks
}
