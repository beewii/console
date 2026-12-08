package pluginhost

import (
	"context"
	"fmt"
	"slices"

	"github.com/beewii/console/pkg/pluginsdk"
	"github.com/beewii/console/pkg/pluginsdk/pluginv1"
)

// RenderSlot asks the live process of plugin for the HTML of request.Slot.
// Only a tenant plugin whose live process declares the slot, with a
// permission among request.Permissions when the slot names one, is asked;
// any other is ErrNotFound. A dead plugin is restarted first. ctx bounds the
// wait and the call, and the caller checks the activation of the tenant.
func (m *Manager) RenderSlot(ctx context.Context, plugin string, request pluginsdk.SlotRequest) (string, error) {
	live, err := m.live(ctx, plugin, func(p Plugin) bool {
		return p.Manifest.Scope == pluginsdk.ScopeTenant && slices.ContainsFunc(p.Manifest.Slots, func(slot pluginsdk.Slot) bool {
			return slot.Name == request.Slot && (slot.Permission == "" || request.HasPermission(slot.Permission))
		})
	})
	if err != nil {
		return "", err
	}
	response, err := live.rpc.RenderSlot(ctx, &pluginv1.RenderSlotRequest{
		Slot:             request.Slot,
		TenantId:         request.TenantID,
		UserId:           request.UserID,
		OrganizationSlug: request.OrganizationSlug,
		Locale:           request.Locale,
		Permissions:      slices.Clone(request.Permissions),
	})
	if err != nil {
		return "", fmt.Errorf("plugin %s: slot %s: %w", plugin, request.Slot, hookFailure(err))
	}
	return response.GetHtml(), nil
}
