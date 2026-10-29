package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"

	"github.com/beewii/console/internal/core/appsync/domain"
)

// maxPreconditionRounds bounds the conditional writes of one member in one
// step: each 412 is read back and written again at most this many times
// before the tenant is retried on its own backoff.
const maxPreconditionRounds = 3

// memberSteps serializes the steps of each member in one application that
// carries member locale: a PUT and the ETag it records, a read-back and the
// adoption it leads to. One lock covers every member of the application; a
// step holds it for one member only.
//
// unanswered holds the member PUTs whose response was lost: until one of them
// gets an answer it is sent again with the same body, condition and request
// ID before anything else for that member, and the member's events wait.
// adopted holds the representation an application returned when its locale
// was adopted, so the reconciliation that the adoption triggers does not
// write it back to the application that made the choice.
type memberSteps struct {
	sync.Mutex
	unanswered map[string]domain.Write
	adopted    map[string]map[string]string
}

func newMemberSteps() memberSteps {
	return memberSteps{unanswered: map[string]domain.Write{}, adopted: map[string]map[string]string{}}
}

// forgetAdopted makes the next reconciliation write every member: after
// events were missed or another worker held the lease, an adopted
// representation may no longer be what the application holds.
func (m *memberSteps) forgetAdopted() {
	m.Lock()
	defer m.Unlock()
	clear(m.adopted)
}

// settleUnanswered drops the unanswered writes of a tenant that its
// reconciliation no longer sends, such as those of a member or a tenant purged
// since: nothing would answer them, and the member's events would wait, and
// with them the application's whole feed, forever.
func (m *memberSteps) settleUnanswered(tenantID string, writes []domain.Write) {
	m.Lock()
	defer m.Unlock()
	for path := range m.unanswered {
		if owner, _, _ := domain.ParseMemberPath(path); owner == tenantID && !slices.ContainsFunc(writes, func(write domain.Write) bool { return write.Path == path }) {
			delete(m.unanswered, path)
		}
	}
}

func preconditionFailed(err error) bool {
	var requestErr *domain.RequestError
	return errors.As(err, &requestErr) && requestErr.Status == http.StatusPreconditionFailed
}

// putMember sends one member write to an application that carries member
// locale. It carries If-Match with the ETag recorded for the member, and the
// ETag it gets back is recorded in the same step. A 412 means the member
// changed there meanwhile: it is read back and the adoption rule applied
// before writing again, so a language chosen there concurrently is adopted
// instead of overwritten. A write is skipped while the application holds the
// representation whose locale was just adopted from it. An unanswered write
// is sent again first; once it succeeds, the caller's write follows when the
// desired representation has moved on since.
func (s *Syncer) putMember(ctx context.Context, tenantID, memberID string, write domain.Write) error {
	s.members.Lock()
	defer s.members.Unlock()
	var desired map[string]string
	if pending, ok := s.members.unanswered[write.Path]; ok {
		desired = write.Body
		write = pending
	} else {
		if held, ok := s.members.adopted[write.Path]; ok && domain.CompareMember(held, write.Body) == domain.MemberEqual {
			return nil
		}
		etag, found, err := s.store.MemberETag(ctx, s.app.ID, tenantID, memberID)
		if err != nil {
			return fmt.Errorf("read member etag: %w", err)
		}
		if found {
			write.IfMatch = etag
		}
		write.RequestID = s.sent.issue()
	}
	for round := 0; ; round++ {
		var etag string
		err := s.retry(ctx, func() (callErr error) {
			etag, callErr = s.client.Put(ctx, s.app, write)
			return callErr
		})
		if domain.NoResponse(err) {
			s.members.unanswered[write.Path] = write
			return err
		}
		delete(s.members.unanswered, write.Path)
		if err == nil {
			delete(s.members.adopted, write.Path)
			if err := s.recordMemberETag(ctx, tenantID, memberID, etag); err != nil {
				return err
			}
			if desired == nil || domain.CompareMember(write.Body, desired) == domain.MemberEqual {
				return nil
			}
			write = domain.Write{Path: write.Path, Body: desired, IfMatch: etag, RequestID: s.sent.issue()}
			desired = nil
			continue
		}
		if !preconditionFailed(err) || round == maxPreconditionRounds {
			return err
		}
		next, done, err := s.readBackRefused(ctx, tenantID, memberID, write.Body)
		if err != nil || done {
			return err
		}
		// The read-back built next from the desired representation as it is now.
		next.RequestID = s.sent.issue()
		write, desired = next, nil
	}
}

// readBackRefused reads a member whose conditional write was refused and
// applies the adoption rule against the desired representation as it is now.
// A member holding exactly the refused body holds the console's own write,
// such as one whose response was lost: its ETag is the console's, and only
// the desired representation, when it has moved on, is written. done reports
// that nothing remains to write; otherwise next is the write to send,
// conditioned on the ETag just read.
func (s *Syncer) readBackRefused(ctx context.Context, tenantID, memberID string, refused map[string]string) (next domain.Write, done bool, err error) {
	path := domain.MemberPath(tenantID, memberID)
	held, found, err := s.readMember(ctx, tenantID, memberID)
	if err != nil {
		return domain.Write{}, false, err
	}
	if !found {
		// The recorded ETag names a member the application no longer holds;
		// the write creates it.
		if err := s.store.ForgetMemberETag(ctx, s.app.ID, tenantID, memberID); err != nil {
			return domain.Write{}, false, fmt.Errorf("forget member etag: %w", err)
		}
		desired, ok, err := s.desired.Member(ctx, tenantID, memberID)
		if err != nil || !ok {
			return domain.Write{}, !ok, desiredErr(err)
		}
		return domain.Write{Path: path, Body: domain.MemberBody(desired, true)}, false, nil
	}
	if domain.CompareMember(held.Representation, refused) == domain.MemberEqual {
		if err := s.recordMemberETag(ctx, tenantID, memberID, held.ETag); err != nil {
			return domain.Write{}, false, err
		}
		desired, ok, err := s.desired.Member(ctx, tenantID, memberID)
		if err != nil || !ok {
			return domain.Write{}, true, desiredErr(err)
		}
		body := domain.MemberBody(desired, true)
		if domain.CompareMember(held.Representation, body) == domain.MemberEqual {
			return domain.Write{}, true, nil
		}
		return domain.Write{Path: path, Body: body, IfMatch: held.ETag}, false, nil
	}
	difference, body, err := s.applyAdoptionRule(ctx, tenantID, memberID, held)
	if err != nil || difference != domain.MemberDiffers {
		return domain.Write{}, true, err
	}
	if body == nil {
		// A member the console does not have is only ever suspended.
		if held.Representation["status"] != domain.ResourceActive {
			return domain.Write{}, true, nil
		}
		body = maps.Clone(held.Representation)
		body["status"] = domain.ResourceSuspended
	}
	return domain.Write{Path: path, Body: body, IfMatch: held.ETag}, false, nil
}

func desiredErr(err error) error {
	if err != nil {
		return fmt.Errorf("read desired member: %w", err)
	}
	return nil
}

// applyAdoptionRule compares a member read back from the application with
// the console's desired representation, read now. Equal records its ETag as
// the console's own. A difference by locale only is the person's choice: it is
// adopted, which publishes a member change that every other application then
// receives, and the ETag recorded as the console's own. Any other difference,
// including a locale the console refuses, is returned with the desired body,
// nil when the console does not have the member, for the caller to reconcile.
func (s *Syncer) applyAdoptionRule(ctx context.Context, tenantID, memberID string, held domain.RemoteMember) (domain.MemberDifference, map[string]string, error) {
	path := domain.MemberPath(tenantID, memberID)
	desired, ok, err := s.desired.Member(ctx, tenantID, memberID)
	if err != nil {
		return domain.MemberDiffers, nil, desiredErr(err)
	}
	if !ok {
		delete(s.members.adopted, path)
		return domain.MemberDiffers, nil, nil
	}
	body := domain.MemberBody(desired, true)
	difference := domain.CompareMember(held.Representation, body)
	if difference == domain.MemberLocaleOnly {
		err := s.locales.AdoptMemberLocale(ctx, s.app.ID, tenantID, memberID, held.Representation["locale"])
		switch {
		case errors.Is(err, domain.ErrLocaleRefused):
			s.logger.WarnContext(ctx, "member locale not adopted", "tenant_id", tenantID, "member_id", memberID)
			difference = domain.MemberDiffers
		case err != nil:
			return domain.MemberDiffers, nil, fmt.Errorf("adopt member locale: %w", err)
		default:
			s.logger.InfoContext(ctx, "member locale adopted", "tenant_id", tenantID, "member_id", memberID)
			s.members.adopted[path] = maps.Clone(held.Representation)
		}
	}
	if difference == domain.MemberDiffers {
		delete(s.members.adopted, path)
		return difference, body, nil
	}
	return difference, nil, s.recordMemberETag(ctx, tenantID, memberID, held.ETag)
}

// readMember reads one member back, retrying a rate-limited read in place.
func (s *Syncer) readMember(ctx context.Context, tenantID, memberID string) (held domain.RemoteMember, found bool, err error) {
	err = s.retry(ctx, func() (callErr error) {
		held, found, callErr = s.client.Member(ctx, s.app, tenantID, memberID)
		return callErr
	})
	return held, found, err
}

// recordMemberETag keeps the ETag of the member as the application now holds
// it from the console; an application that returned none leaves nothing to
// compare an event with.
func (s *Syncer) recordMemberETag(ctx context.Context, tenantID, memberID, etag string) error {
	if etag == "" {
		if err := s.store.ForgetMemberETag(ctx, s.app.ID, tenantID, memberID); err != nil {
			return fmt.Errorf("forget member etag: %w", err)
		}
		return nil
	}
	recorded, found, err := s.store.MemberETag(ctx, s.app.ID, tenantID, memberID)
	if err != nil {
		return fmt.Errorf("read member etag: %w", err)
	}
	if found && recorded == etag {
		return nil
	}
	if err := s.store.SaveMemberETag(ctx, s.app.ID, tenantID, memberID, etag); err != nil {
		return fmt.Errorf("record member etag: %w", err)
	}
	return nil
}

// observeMember handles one member event of an application that carries
// member locale. An event of a write the console issued, or carrying the ETag
// recorded for the console's last write, is its own. Any other is read back
// and the adoption rule applied: own reports that nothing is left to
// reconcile. deferred reports that a write of the member is still unanswered;
// the event then waits and the page is not checkpointed.
func (s *Syncer) observeMember(ctx context.Context, event domain.Event) (own, deferred bool, err error) {
	if s.sent.has(event.RequestID) {
		return true, false, nil
	}
	s.members.Lock()
	defer s.members.Unlock()
	if _, pending := s.members.unanswered[domain.MemberPath(event.TenantID, event.MemberID)]; pending {
		return false, true, nil
	}
	recorded, found, err := s.store.MemberETag(ctx, s.app.ID, event.TenantID, event.MemberID)
	if err != nil {
		return false, false, fmt.Errorf("read member etag: %w", err)
	}
	if found && event.ETag != "" && event.ETag == recorded {
		return true, false, nil
	}
	held, found, err := s.readMember(ctx, event.TenantID, event.MemberID)
	if err != nil || !found {
		return false, false, err
	}
	difference, _, err := s.applyAdoptionRule(ctx, event.TenantID, event.MemberID, held)
	return difference != domain.MemberDiffers, false, err
}
