package service

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/beewii/console/internal/core/appsync/domain"
)

const (
	memberPath = "/v1/tenants/a/members/a-owner"
	draft3     = "0.1.0-draft.3"
)

// memberApp is an application holding members with ETags: it honors
// If-Match, keeps the ETag of an identical PUT, and answers member reads.
type memberApp struct {
	fakeWriter
	members    map[string]map[string]string
	etags      map[string]int
	conditions []string
	bodies     []map[string]string
	ids        []string
	lose       int
	drop       int
	refuse     map[string]error
	reads      int
}

func newMemberApp(contract string) *memberApp {
	return &memberApp{fakeWriter: fakeWriter{contract: contract}, members: map[string]map[string]string{}, etags: map[string]int{}}
}

func etagOf(n int) string { return fmt.Sprintf(`W/"u-%d"`, n) }

// choose is a change the person makes in the application itself.
func (m *memberApp) choose(path, locale string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if locale == "" {
		delete(m.members[path], "locale")
	} else {
		m.members[path]["locale"] = locale
	}
	m.etags[path]++
	return etagOf(m.etags[path])
}

func (m *memberApp) Put(ctx context.Context, app domain.App, write domain.Write) (string, error) {
	if _, _, member := domain.ParseMemberPath(write.Path); !member {
		return m.fakeWriter.Put(ctx, app, write)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.conditions = append(m.conditions, write.IfMatch)
	m.bodies = append(m.bodies, maps.Clone(write.Body))
	m.ids = append(m.ids, write.RequestID)
	m.puts = append(m.puts, write.Path)
	if err := m.refuse[write.Path]; err != nil {
		return "", err
	}
	if m.drop > 0 {
		m.drop--
		return "", &domain.RequestError{Code: "timeout"}
	}
	held, exists := m.members[write.Path]
	if write.IfMatch != "" && (!exists || write.IfMatch != etagOf(m.etags[write.Path])) {
		return "", &domain.RequestError{Code: "precondition_failed", Status: http.StatusPreconditionFailed}
	}
	if !exists || !maps.Equal(held, write.Body) {
		m.members[write.Path] = maps.Clone(write.Body)
		m.etags[write.Path]++
	}
	if m.lose > 0 {
		m.lose--
		return "", &domain.RequestError{Code: "timeout"}
	}
	return etagOf(m.etags[write.Path]), nil
}

func (m *memberApp) Member(_ context.Context, _ domain.App, tenantID, memberID string) (domain.RemoteMember, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	path := domain.MemberPath(tenantID, memberID)
	held, ok := m.members[path]
	if !ok {
		return domain.RemoteMember{}, false, nil
	}
	return domain.RemoteMember{Representation: maps.Clone(held), ETag: etagOf(m.etags[path])}, true, nil
}

// memberFixture syncs tenant a, whose owner chose French in the console,
// into a draft.3 application once.
func memberFixture(t *testing.T) (*Syncer, *memberApp, *fakeStore, *fakeAdopter, map[string]domain.TenantSnapshot) {
	t.Helper()
	snapshot := tenant("a")
	snapshot.Members[0].Locale = "fr"
	snapshots := map[string]domain.TenantSnapshot{"a": snapshot}
	app, store := newMemberApp(draft3), &fakeStore{eventCursor: "c1"}
	adopter := &fakeAdopter{desired: &snapshots}
	syncer := newTestSyncer(t, fakeDesired{snapshots: snapshots}, &fakeFeed{}, store, app)
	syncer.locales = adopter
	if err := syncer.fullPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	return syncer, app, store, adopter, snapshots
}

func (m *memberApp) memberPuts() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.conditions)
}

func TestDraft3MemberWriteCarriesLocaleAndRecordsItsETag(t *testing.T) {
	syncer, app, store, _, _ := memberFixture(t)
	if app.bodies[0]["locale"] != "fr" || app.conditions[0] != "" {
		t.Fatalf("first write body=%v condition=%q", app.bodies[0], app.conditions[0])
	}
	if store.etags["chat/a/a-owner"] != etagOf(1) {
		t.Fatalf("etags=%v", store.etags)
	}
	// The next pass is conditioned on the recorded ETag and changes nothing.
	if err := syncer.fullPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if app.conditions[1] != etagOf(1) || app.etags[memberPath] != 1 {
		t.Fatalf("conditions=%v etag=%d", app.conditions, app.etags[memberPath])
	}
}

func TestDraft2ApplicationIsNeverSentNorReadForALocale(t *testing.T) {
	snapshot := tenant("a")
	snapshot.Members[0].Locale = "fr"
	store := &fakeStore{eventCursor: "c1"}
	writer := &fakeWriter{contract: "0.1.0-draft.2", feed: map[string]domain.EventPage{"c1": {Next: "c2", Events: []domain.Event{
		{Type: "member.updated.v1", TenantID: "a", MemberID: "a-owner", ETag: etagOf(9), RequestID: domain.NewRequestID()},
	}}}}
	adopter := &fakeAdopter{}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": snapshot}}, &fakeFeed{}, store, writer)
	syncer.locales = adopter
	if err := syncer.fullPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, sent := writer.bodies[memberPath]["locale"]; sent {
		t.Fatalf("draft.2 body=%v", writer.bodies[memberPath])
	}
	if _, err := syncer.observeOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(adopter.adopted) != 0 || len(store.observations) != 1 || !store.observations[0].External || len(store.etags) != 0 {
		t.Fatalf("adopted=%v observations=%+v etags=%v", adopter.adopted, store.observations, store.etags)
	}
}

func TestOwnMemberWritesAreSkippedWithoutAReadBack(t *testing.T) {
	syncer, app, store, adopter, _ := memberFixture(t)
	app.feed = map[string]domain.EventPage{"c1": {Next: "c2", Events: []domain.Event{
		// The console's own write, told by its recorded ETag even with a
		// request ID the console no longer remembers.
		{Type: "member.updated.v1", TenantID: "a", MemberID: "a-owner", ETag: etagOf(1), RequestID: domain.NewRequestID()},
		// Its own request ID, whatever the ETag.
		{Type: "member.updated.v1", TenantID: "a", MemberID: "a-owner", ETag: etagOf(7), RequestID: app.ids[0]},
	}}}
	if _, err := syncer.observeOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if app.reads != 0 || len(adopter.adopted) != 0 || len(store.observations) != 1 || store.observations[0].External {
		t.Fatalf("reads=%d adopted=%v observations=%+v", app.reads, adopter.adopted, store.observations)
	}
}

func TestLocaleChosenInTheApplicationIsAdoptedAndNotWrittenBack(t *testing.T) {
	syncer, app, store, adopter, _ := memberFixture(t)
	etag := app.choose(memberPath, "es")
	app.feed = map[string]domain.EventPage{"c1": {Next: "c2", Events: []domain.Event{
		{Type: "member.updated.v1", TenantID: "a", MemberID: "a-owner", ETag: etag, RequestID: domain.NewRequestID()},
	}}}
	if _, err := syncer.observeOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(adopter.adopted, []string{"chat:a-owner:es"}) || store.etags["chat/a/a-owner"] != etag || store.eventCursor != "c2" {
		t.Fatalf("adopted=%v etags=%v cursor=%q", adopter.adopted, store.etags, store.eventCursor)
	}
	if len(store.observations) != 1 || store.observations[0].External {
		t.Fatalf("an adopted choice is no drift: %+v", store.observations)
	}
	// The adoption touches the tenant; its reconciliation leaves the
	// application that made the choice alone.
	before := app.memberPuts()
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if app.memberPuts() != before || app.members[memberPath]["locale"] != "es" {
		t.Fatalf("written back: puts=%d members=%v", app.memberPuts()-before, app.members[memberPath])
	}
}

func TestLocaleWithOtherDriftIsReconciledNotAdopted(t *testing.T) {
	syncer, app, store, adopter, _ := memberFixture(t)
	app.choose(memberPath, "es")
	app.mu.Lock()
	app.members[memberPath]["display_name"] = "Renamed"
	app.etags[memberPath]++
	etag := etagOf(app.etags[memberPath])
	app.mu.Unlock()
	app.feed = map[string]domain.EventPage{"c1": {Next: "c2", Events: []domain.Event{
		{Type: "member.updated.v1", TenantID: "a", MemberID: "a-owner", ETag: etag, RequestID: domain.NewRequestID()},
	}}}
	if _, err := syncer.observeOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(adopter.adopted) != 0 || len(store.observations) != 1 || !store.observations[0].External {
		t.Fatalf("adopted=%v observations=%+v", adopter.adopted, store.observations)
	}
	// The reconciliation's stale condition is refused, read back, and the
	// desired representation written with the ETag just read.
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if held := app.members[memberPath]; held["locale"] != "fr" || held["display_name"] != "" {
		t.Fatalf("held=%v", held)
	}
	if n := len(app.conditions); app.conditions[n-2] != etagOf(1) || app.conditions[n-1] != etag {
		t.Fatalf("conditions=%v", app.conditions)
	}
}

func TestRefusedLocaleIsReconciledAsDrift(t *testing.T) {
	syncer, app, store, adopter, _ := memberFixture(t)
	adopter.refuse = map[string]bool{"es": true}
	etag := app.choose(memberPath, "es")
	app.feed = map[string]domain.EventPage{"c1": {Next: "c2", Events: []domain.Event{
		{Type: "member.updated.v1", TenantID: "a", MemberID: "a-owner", ETag: etag, RequestID: domain.NewRequestID()},
	}}}
	if _, err := syncer.observeOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(store.observations) != 1 || !store.observations[0].External || store.eventCursor != "c2" {
		t.Fatalf("observations=%+v cursor=%q", store.observations, store.eventCursor)
	}
}

func TestPreconditionFailedAdoptsTheConcurrentChoice(t *testing.T) {
	syncer, app, store, adopter, snapshots := memberFixture(t)
	// The person chooses Spanish in the application while the console
	// writes the member again, here for a pass, before the event is read.
	etag := app.choose(memberPath, "es")
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(adopter.adopted, []string{"chat:a-owner:es"}) || app.members[memberPath]["locale"] != "es" {
		t.Fatalf("adopted=%v held=%v", adopter.adopted, app.members[memberPath])
	}
	if snapshots["a"].Members[0].Locale != "es" || store.etags["chat/a/a-owner"] != etag {
		t.Fatalf("desired=%+v etags=%v", snapshots["a"].Members[0], store.etags)
	}
	// One refused write, no write after the adoption.
	if n := len(app.conditions); app.conditions[n-1] != etagOf(1) {
		t.Fatalf("conditions=%v", app.conditions)
	}
}

func TestEventWaitsWhileAMemberWriteIsUnanswered(t *testing.T) {
	syncer, app, store, _, snapshots := memberFixture(t)
	snapshot := snapshots["a"]
	snapshot.Members[0].DisplayName = "Ada"
	snapshots["a"] = snapshot
	app.lose = 1
	if err := syncer.reconcile(context.Background(), "a"); !domain.NoResponse(err) {
		t.Fatalf("reconcile = %v", err)
	}
	lost := len(app.bodies) - 1
	// The write landed but its answer was lost; its event arrives first.
	app.feed = map[string]domain.EventPage{"c1": {Next: "c2", Events: []domain.Event{
		{Type: "member.updated.v1", TenantID: "a", MemberID: "a-owner", ETag: etagOf(2), RequestID: domain.NewRequestID()},
	}}}
	if delay, err := syncer.observeOnce(context.Background()); err != nil || delay != minBackoff {
		t.Fatalf("delay=%s err=%v", delay, err)
	}
	if store.eventCursor != "c1" || len(store.observations) != 0 || app.reads != 0 {
		t.Fatalf("checkpointed past a deferred event: cursor=%q observations=%v reads=%d", store.eventCursor, store.observations, app.reads)
	}
	// Meanwhile the desired value moves on; the retry still sends the same
	// body, condition and request ID, and then the newer value.
	snapshot.Members[0].Locale = "es"
	snapshots["a"] = snapshot
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(app.bodies[lost+1], app.bodies[lost]) || app.conditions[lost+1] != app.conditions[lost] || app.ids[lost+1] != app.ids[lost] {
		t.Fatalf("retry differs: %v %q %q / %v %q %q", app.bodies[lost], app.conditions[lost], app.ids[lost], app.bodies[lost+1], app.conditions[lost+1], app.ids[lost+1])
	}
	if held := app.members[memberPath]; held["locale"] != "es" || held["display_name"] != "Ada" {
		t.Fatalf("held=%v", held)
	}
	if _, err := syncer.observeOnce(context.Background()); err != nil || store.eventCursor != "c2" {
		t.Fatalf("cursor=%q err=%v", store.eventCursor, err)
	}
}

func TestReplayedMemberWriteIsFollowedByTheNewerDesiredValue(t *testing.T) {
	syncer, app, _, _, snapshots := memberFixture(t)
	snapshot := snapshots["a"]
	snapshot.Members[0].DisplayName = "Ada"
	snapshots["a"] = snapshot
	app.drop = 1
	if err := syncer.reconcile(context.Background(), "a"); !domain.NoResponse(err) {
		t.Fatalf("reconcile = %v", err)
	}
	lost := len(app.bodies) - 1
	// The write never reached the application, and the desired value moves
	// on before it is sent again.
	snapshot.Members[0].Locale = "es"
	snapshots["a"] = snapshot
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(app.bodies[lost+1], app.bodies[lost]) || app.ids[lost+1] != app.ids[lost] {
		t.Fatalf("retry differs: %v %q / %v %q", app.bodies[lost], app.ids[lost], app.bodies[lost+1], app.ids[lost+1])
	}
	if len(app.bodies) != lost+3 || app.bodies[lost+2]["locale"] != "es" || app.conditions[lost+2] != etagOf(2) {
		t.Fatalf("newer write = %v if-match %q", app.bodies[lost+2], app.conditions[lost+2])
	}
	if held := app.members[memberPath]; held["locale"] != "es" || held["display_name"] != "Ada" {
		t.Fatalf("held=%v", held)
	}
}

func TestUnansweredWriteOfAPurgedTenantNoLongerHoldsTheFeed(t *testing.T) {
	syncer, app, store, _, snapshots := memberFixture(t)
	snapshot := snapshots["a"]
	snapshot.Members[0].DisplayName = "Ada"
	snapshots["a"] = snapshot
	app.lose = 1
	if err := syncer.reconcile(context.Background(), "a"); !domain.NoResponse(err) {
		t.Fatalf("reconcile = %v", err)
	}
	app.feed = map[string]domain.EventPage{"c1": {Next: "c2", Events: []domain.Event{
		{Type: "member.updated.v1", TenantID: "a", MemberID: "a-owner", ETag: etagOf(2), RequestID: domain.NewRequestID()},
	}}}
	// The tenant is purged before the write is answered: nothing will send
	// it again, so its event no longer waits.
	store.purged = map[string]bool{"a": true}
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := syncer.observeOnce(context.Background()); err != nil || store.eventCursor != "c2" {
		t.Fatalf("cursor=%q err=%v", store.eventCursor, err)
	}
}

// cursorProbe runs probe when the observation captures the feed's end.
type cursorProbe struct {
	*memberApp
	probe func()
}

func (c cursorProbe) EventCursor(ctx context.Context, app domain.App) (string, error) {
	c.probe()
	return c.memberApp.EventCursor(ctx, app)
}

func TestManifestIsReadBeforeObservationStarts(t *testing.T) {
	known := make(chan bool, 1)
	var syncer *Syncer
	writer := cursorProbe{memberApp: newMemberApp(draft3), probe: func() {
		select {
		case known <- syncer.memberLocale.Load():
		default:
		}
	}}
	syncer = newTestSyncer(t, fakeDesired{}, &fakeFeed{}, &fakeStore{}, writer)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = syncer.Run(ctx) }()
	select {
	case locale := <-known:
		if !locale {
			t.Fatal("observation started before the manifest was read")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the event cursor was never captured")
	}
}

func TestRefusedMemberWriteIsRecordedWithoutLoopingOrUndoingTheAdoption(t *testing.T) {
	syncer, app, store, _, snapshots := memberFixture(t)
	snapshot := snapshots["a"]
	snapshot.Members[0].Locale = "es"
	snapshots["a"] = snapshot
	app.refuse = map[string]error{memberPath: &domain.RequestError{Code: "platform_admin_protected", Status: http.StatusConflict}}
	before := app.memberPuts()
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if app.memberPuts()-before != 1 || store.records[len(store.records)-1] != (record{"a", "platform_admin_protected"}) {
		t.Fatalf("puts=%d records=%v", app.memberPuts()-before, store.records)
	}
	if snapshots["a"].Members[0].Locale != "es" {
		t.Fatal("the desired value was rolled back")
	}
	// The member's steps are not blocked: its next event is handled.
	app.feed = map[string]domain.EventPage{"c1": {Next: "c2", Events: []domain.Event{
		{Type: "member.updated.v1", TenantID: "a", MemberID: "a-owner", ETag: etagOf(5), RequestID: domain.NewRequestID()},
	}}}
	if _, err := syncer.observeOnce(context.Background()); err != nil || store.eventCursor != "c2" {
		t.Fatalf("cursor=%q err=%v", store.eventCursor, err)
	}
	if !strings.HasPrefix(app.conditions[len(app.conditions)-1], `W/"u-`) {
		t.Fatalf("conditions=%v", app.conditions)
	}
}
