package pluginhost

import (
	"context"
	"fmt"
	"slices"

	"github.com/beewii/console/pkg/pluginsdk"
	"github.com/beewii/console/pkg/pluginsdk/pluginv1"
)

// RenderSlot asks the live process of plugin for the HTML of request.Slot.
// Only a tenant plugin whose live process declares the slot is asked, when
// the slot names no permission or grant, given the permissions that process
// declares, returns it; any other is ErrNotFound. The request carries the
// keys grant returns. A dead plugin is restarted first. ctx bounds the wait,
// grant and the call, and the caller checks the activation of the tenant.
func (m *Manager) RenderSlot(ctx context.Context, plugin string, request pluginsdk.SlotRequest, grant func(declared []pluginsdk.Permission) ([]string, error)) (string, error) {
	declares := func(slot pluginsdk.Slot) bool { return slot.Name == request.Slot }
	live, err := m.live(ctx, plugin, func(p Plugin) bool {
		return p.Manifest.Scope == pluginsdk.ScopeTenant && slices.ContainsFunc(p.Manifest.Slots, declares)
	})
	if err != nil {
		return "", err
	}
	// The grants count against the roles the serving process declares, as
	// on its pages, not those of the manifest the caller listed.
	permissions, err := grant(live.plugin.Manifest.Permissions)
	if err != nil {
		return "", fmt.Errorf("plugin %s: slot %s: read grants: %w", plugin, request.Slot, err)
	}
	slot := live.plugin.Manifest.Slots[slices.IndexFunc(live.plugin.Manifest.Slots, declares)]
	if slot.Permission != "" && !slices.Contains(permissions, slot.Permission) {
		return "", fmt.Errorf("plugin %s: %w", plugin, ErrNotFound)
	}
	request.Permissions = permissions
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
