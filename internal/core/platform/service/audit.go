package service

import (
	"context"
	"fmt"

	"github.com/beewii/console/internal/core/platform/domain"
)

// AuditEvents returns one page of the platform journal under audit.read. A
// page out of range is clamped to the first or the last one an offset can
// reach.
func (s *Service) AuditEvents(ctx context.Context, actor domain.Actor, filter domain.AuditFilter, page int) (domain.AuditPage, error) {
	if err := authorizeAudit(actor, filter); err != nil {
		return domain.AuditPage{}, err
	}
	page = domain.ClampAuditPage(page)
	events, err := s.store.AuditEvents(ctx, filter, (page-1)*domain.AuditPageSize, domain.AuditPageSize+1)
	if err != nil {
		return domain.AuditPage{}, fmt.Errorf("list platform audit: %w", err)
	}
	more := len(events) > domain.AuditPageSize
	return domain.AuditPage{Events: hideMembers(actor, events[:min(len(events), domain.AuditPageSize)]), Page: page, More: more}, nil
}

// AuditExport returns every record of the platform journal that matches
// filter, newest first, or ErrExportTooLarge past domain.MaxAuditExport: an
// export is never cut short.
func (s *Service) AuditExport(ctx context.Context, actor domain.Actor, filter domain.AuditFilter) ([]domain.AuditEvent, error) {
	if err := authorizeAudit(actor, filter); err != nil {
		return nil, err
	}
	events, err := s.store.AuditEvents(ctx, filter, 0, domain.MaxAuditExport+1)
	if err != nil {
		return nil, fmt.Errorf("export platform audit: %w", err)
	}
	if len(events) > domain.MaxAuditExport {
		return nil, domain.ErrExportTooLarge
	}
	return hideMembers(actor, events), nil
}

// AuditActors returns the principals who acted in the platform journal, for
// the actor filter.
func (s *Service) AuditActors(ctx context.Context, actor domain.Actor) ([]domain.AuditActor, error) {
	if err := domain.Authorize(actor, domain.PermissionAuditRead); err != nil {
		return nil, err
	}
	actors, err := s.store.AuditActors(ctx)
	if err != nil {
		return nil, fmt.Errorf("list platform audit actors: %w", err)
	}
	return actors, nil
}

func authorizeAudit(actor domain.Actor, filter domain.AuditFilter) error {
	if err := domain.Authorize(actor, domain.PermissionAuditRead); err != nil {
		return err
	}
	return filter.Validate()
}

// hideMembers withholds the address of a platform_member subject from a
// viewer without team.read, who may not read the roster. The actor's
// address stays: audit.read names who acted.
func hideMembers(actor domain.Actor, events []domain.AuditEvent) []domain.AuditEvent {
	if domain.Authorize(actor, domain.PermissionTeamRead) == nil {
		return events
	}
	for i := range events {
		if events[i].SubjectType == domain.SubjectPlatformMember {
			events[i].SubjectName = ""
		}
	}
	return events
}
