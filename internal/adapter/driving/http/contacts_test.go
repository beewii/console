package httpadapter

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

const httpContactID = "00000000-0000-0000-0000-000000000777"

// contactPlatform records the acts and answers with the set error.
type contactPlatform struct {
	fakePlatform
	status   platformdomain.Status
	reads    int
	readErr  error
	acts     []string
	contact  platformdomain.NewContact
	target   string
	actErr   error
	contacts []platformdomain.Contact
}

func (p *contactPlatform) Tenant(ctx context.Context, actor platformdomain.Actor, tenantID string) (platformdomain.Tenant, error) {
	tenant, err := p.fakePlatform.Tenant(ctx, actor, tenantID)
	if p.status != "" {
		tenant.Status = p.status
	}
	return tenant, err
}
func (p *contactPlatform) Contacts(ctx context.Context, actor platformdomain.Actor, tenantID string) ([]platformdomain.Contact, error) {
	p.reads++
	if p.readErr != nil {
		return nil, p.readErr
	}
	if p.contacts != nil {
		return p.contacts, nil
	}
	return p.fakePlatform.Contacts(ctx, actor, tenantID)
}
func (p *contactPlatform) AddContact(_ context.Context, _ platformdomain.Actor, _ string, contact platformdomain.NewContact) error {
	p.acts, p.contact = append(p.acts, "add"), contact
	return p.actErr
}
func (p *contactPlatform) AddOwner(_ context.Context, _ platformdomain.Actor, _ string, contact platformdomain.NewContact) error {
	p.acts, p.contact = append(p.acts, "owner"), contact
	return p.actErr
}
func (p *contactPlatform) SetContactFunctions(_ context.Context, _ platformdomain.Actor, _, userID string, functions []string) error {
	p.acts, p.target, p.contact.Functions = append(p.acts, "functions"), userID, functions
	return p.actErr
}
func (p *contactPlatform) CorrectContact(_ context.Context, _ platformdomain.Actor, _, userID, email, displayName string) error {
	p.acts, p.target, p.contact.Email, p.contact.DisplayName = append(p.acts, "correct"), userID, email, displayName
	return p.actErr
}
func (p *contactPlatform) SetContactStatus(_ context.Context, _ platformdomain.Actor, _, userID string, _ platformdomain.Status) error {
	p.acts, p.target = append(p.acts, "status"), userID
	return p.actErr
}
func (p *contactPlatform) RequeueContactEmail(_ context.Context, _ platformdomain.Actor, _, userID string) error {
	p.acts, p.target = append(p.acts, "resend"), userID
	return p.actErr
}

func TestPlatformContactsTabNamesContactsAndRecordsTheOpening(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &contactPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	expectPage(t, handler, base+"/contacts", http.StatusOK, "Ada Owner", "owner@example.test", "dpo@example.test", ">Privacy<", "Opening this tab is recorded", `action="/platform/tenants/`+httpTenantID+`/contacts"`, `action="/platform/tenants/`+httpTenantID+`/contacts/owner"`)
	if platform.reads == 0 {
		t.Fatal("the store did not read the contacts")
	}
	// Every other page leaves them unread.
	platform.reads = 0
	for _, page := range []string{base, base + "?tab=follow-up", base + "?tab=domains", base + "?tab=activity", base + "?tab=provisioning", base + "/provisioning"} {
		if body := get(t, handler, page, false).Body.String(); strings.Contains(body, "@example.test") {
			t.Fatalf("%s names a person", page)
		}
	}
	if platform.reads != 0 {
		t.Fatalf("contacts read %d times outside their tab", platform.reads)
	}
	// A read that cannot be recorded shows nothing.
	platform.readErr = errors.New("audit failed")
	if rec := get(t, handler, base+"/contacts", false); rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "@example.test") {
		t.Fatalf("audit failure status=%d", rec.Code)
	}
	platform.readErr = platformdomain.ErrNotFound
	if rec := get(t, handler, base+"/contacts", false); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown tenant status=%d", rec.Code)
	}
}

// Only a contact who never signed in can be corrected or sent the email again.
func TestPlatformContactsOfferWhatTheStateAllows(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &contactPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	url := "http://app.localhost:8080/platform/tenants/" + httpTenantID + "/contacts"
	body := get(t, handler, url, false).Body.String()
	for _, want := range []string{"/contacts/" + httpUserID + "/address", "/contacts/" + httpUserID + "/access-email", "/contacts/" + httpUserID + "/status", "/contacts/" + httpContactID + "/functions", "/contacts/" + httpContactID + "/status"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s", want)
		}
	}
	for _, refused := range []string{"/contacts/" + httpContactID + "/address", "/contacts/" + httpContactID + "/access-email"} {
		if strings.Contains(body, refused) {
			t.Fatalf("offered %s to a person who signed in", refused)
		}
	}
	// A suspended tenant sends no email, but a designation can still be withdrawn.
	platform.status = platformdomain.StatusSuspended
	body = get(t, handler, url, false).Body.String()
	for _, refused := range []string{"/address", "/access-email", `/contacts/owner"`} {
		if strings.Contains(body, refused) {
			t.Fatalf("offered %s on a suspended tenant", refused)
		}
	}
	if !strings.Contains(body, "/functions") {
		t.Fatal("withdrawal is not offered on a suspended tenant")
	}
	// A deleted tenant is read only.
	platform.status = platformdomain.StatusDeleted
	body = get(t, handler, url, false).Body.String()
	if !strings.Contains(body, "dpo@example.test") || strings.Contains(body, `method="post" action="/platform/tenants/`+httpTenantID+`/contacts`) {
		t.Fatal("a deleted tenant's contacts are not read only")
	}
}

func TestPlatformContactActs(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &contactPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID + "/contacts"
	for _, test := range []struct {
		path, form, act, notice, shown string
	}{
		{"", "email=dpo%40example.test&display_name=Ada&function=privacy&function=security", "add", "contact-added", "The contact is added."},
		{"/owner", "email=new%40example.test&display_name=Ada", "owner", "owner-added", "The owner is added."},
		{"/" + httpContactID + "/functions", "function=technical", "functions", "contact-updated", "The functions are saved."},
		{"/" + httpContactID + "/address", "email=right%40example.test&display_name=Ada", "correct", "contact-corrected", "The contact is corrected."},
		{"/" + httpContactID + "/status", "status=suspended", "status", "contact-status", "The status is saved."},
		{"/" + httpContactID + "/access-email", "", "resend", "contact-email", "The access email is queued again."},
	} {
		platform.acts = nil
		rec := request(t, handler, http.MethodPost, base+test.path, strings.NewReader(test.form), session())
		if rec.Code != http.StatusSeeOther || !strings.HasSuffix(rec.Header().Get("Location"), "/contacts?notice="+test.notice) {
			t.Fatalf("%s status=%d location=%q", test.act, rec.Code, rec.Header().Get("Location"))
		}
		if len(platform.acts) != 1 || platform.acts[0] != test.act {
			t.Fatalf("%s acts=%v", test.act, platform.acts)
		}
		expectPage(t, handler, "http://app.localhost:8080"+rec.Header().Get("Location"), http.StatusOK, test.shown)
	}
	request(t, handler, http.MethodPost, base, strings.NewReader("email=dpo%40example.test&display_name=Ada&function=privacy&function=security"), session())
	if platform.contact.Email != "dpo@example.test" || len(platform.contact.Functions) != 2 {
		t.Fatalf("contact=%+v", platform.contact)
	}
	// No function withdraws a designation.
	if rec := request(t, handler, http.MethodPost, base+"/"+httpContactID+"/functions", strings.NewReader(""), session()); rec.Code != http.StatusSeeOther || len(platform.contact.Functions) != 0 || platform.target != httpContactID {
		t.Fatalf("withdraw status=%d contact=%+v", rec.Code, platform.contact)
	}
}

func TestPlatformContactRefusalsExplainThemselves(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &contactPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID + "/contacts"
	form := "email=typed%40example.test&display_name=Typed&function=privacy"
	for _, test := range []struct {
		err     error
		code    int
		message string
	}{
		{&platformdomain.ValidationError{Field: "email"}, http.StatusBadRequest, "Enter a complete email address."},
		{&platformdomain.ValidationError{Field: "display_name"}, http.StatusBadRequest, "Enter a name of at most 200 characters."},
		{&platformdomain.ValidationError{Field: "functions"}, http.StatusBadRequest, "Choose at least one function."},
		{platformdomain.ErrConflict, http.StatusConflict, "Another account in this workspace holds that address."},
		{platformdomain.ErrOwnAddress, http.StatusConflict, "You cannot use your own address here."},
		{platformdomain.ErrLastOwner, http.StatusConflict, "last active owner"},
		{platformdomain.ErrMemberLimit, http.StatusConflict, "as many active members as its limit allows"},
		{platformdomain.ErrRefused, http.StatusConflict, "does not allow that"},
	} {
		platform.actErr = test.err
		rec := request(t, handler, http.MethodPost, base, strings.NewReader(form), session())
		body := rec.Body.String()
		if rec.Code != test.code || !strings.Contains(body, `role="alert"`) || !strings.Contains(body, test.message) {
			t.Fatalf("err=%v status=%d", test.err, rec.Code)
		}
		if !strings.Contains(body, `value="typed@example.test"`) || !strings.Contains(body, `value="Typed"`) {
			t.Fatalf("err=%v lost what was typed", test.err)
		}
	}
	// The other form keeps its values to itself.
	platform.actErr = platformdomain.ErrConflict
	body := request(t, handler, http.MethodPost, base+"/owner", strings.NewReader("email=typed%40example.test"), session()).Body.String()
	if strings.Count(body, `value="typed@example.test"`) != 1 {
		t.Fatal("both add forms show what was typed in one")
	}
	// An account that is not a contact does not exist for this page.
	platform.actErr = platformdomain.ErrNotFound
	if rec := request(t, handler, http.MethodPost, base+"/"+httpContactID+"/status", strings.NewReader("status=suspended"), session()); rec.Code != http.StatusNotFound {
		t.Fatalf("not a contact status=%d", rec.Code)
	}
}

func TestPlatformContactActsLogNoAddress(t *testing.T) {
	var logs bytes.Buffer
	auth, tenancy := platformFakes()
	platform := &contactPlatform{}
	handler := NewHandler(Options{PlatformAccess: builtinPlatformAccess{}, Logger: slog.New(slog.NewTextHandler(&logs, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Platform: platform, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Standalone: true, Development: true})
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID + "/contacts"
	for _, test := range []struct {
		err  error
		code int
	}{{nil, http.StatusSeeOther}, {platformdomain.ErrConflict, http.StatusConflict}, {errors.New("store failed"), http.StatusInternalServerError}} {
		platform.actErr = test.err
		if rec := request(t, handler, http.MethodPost, base, strings.NewReader("email=private%40example.test&function=privacy"), session()); rec.Code != test.code {
			t.Fatalf("err=%v status=%d", test.err, rec.Code)
		}
	}
	if !strings.Contains(logs.String(), "change tenant contact") {
		t.Fatal("the failure was not logged")
	}
	if strings.Contains(logs.String(), "private") {
		t.Fatalf("an address reached the logs: %s", logs.String())
	}
}

func TestContactActsRequireThePlatformRole(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.identity = authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000301"}
	platform := &contactPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID + "/contacts"
	if rec := get(t, handler, base, false); rec.Code != http.StatusForbidden || platform.reads != 0 {
		t.Fatalf("read status=%d reads=%d", rec.Code, platform.reads)
	}
	for _, path := range []string{"", "/owner", "/" + httpContactID + "/functions", "/" + httpContactID + "/address", "/" + httpContactID + "/status", "/" + httpContactID + "/access-email"} {
		if rec := request(t, handler, http.MethodPost, base+path, strings.NewReader("email=a%40example.test"), session()); rec.Code != http.StatusForbidden {
			t.Fatalf("%s status=%d", path, rec.Code)
		}
	}
	if len(platform.acts) != 0 {
		t.Fatalf("acts=%v", platform.acts)
	}
}

// When the control plane owns members, the operator reads contacts and changes
// nothing, and an owner problem waits for the control plane.
func TestContactsFollowMemberOwnership(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &contactPlatform{}
	handler := NewHandler(Options{PlatformAccess: builtinPlatformAccess{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: auth, Tenancy: tenancy, Platform: platform, Standalone: true, BaseURL: "http://app.localhost:8080", Development: true, SessionTTL: time.Hour,
		Ownership: map[string]string{"tenant": "local", "tenant_domain": "local", "organization": "local", "member": "control_plane", "organization_membership": "local"}})
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID + "/contacts"
	body := get(t, handler, base, false).Body.String()
	if !strings.Contains(body, "dpo@example.test") || strings.Contains(body, `method="post" action="/platform/tenants/`+httpTenantID+`/contacts`) {
		t.Fatal("contacts are not read only when the control plane owns members")
	}
	if rec := request(t, handler, http.MethodPost, base, strings.NewReader("email=a%40example.test&function=privacy"), session()); rec.Code != http.StatusForbidden || len(platform.acts) != 0 {
		t.Fatalf("add status=%d acts=%v", rec.Code, platform.acts)
	}
	ctx := englishContext(t)
	row := tenantRow{Tenant: platformdomain.Tenant{ID: httpTenantID, Name: "Demo", OwnerState: platformdomain.OwnerMissing}}
	if signals := tenantSignals(ctx, row, false, adminCan); len(signals) != 1 || !strings.Contains(signals[0].Next, "control plane") {
		t.Fatalf("signals=%+v", signals)
	}
	signals := tenantSignals(ctx, row, true, adminCan)
	if len(signals) != 1 || !strings.Contains(signals[0].Next, "add an owner") || !strings.HasSuffix(signals[0].Href, "/contacts") {
		t.Fatalf("signals=%+v", signals)
	}
	// A viewer who may not read contacts is led to the tenant page, and a
	// viewer who may not add an owner is told no step to take.
	if signals := tenantSignals(ctx, row, true, ui.PlatformCan{Tenants: true}); len(signals) != 1 || signals[0].Href != "/platform/tenants/"+httpTenantID || signals[0].Next != "" {
		t.Fatalf("signals=%+v", signals)
	}
	if signals := tenantSignals(ctx, row, true, ui.PlatformCan{Tenants: true, Contacts: true, ManageContacts: true}); len(signals) != 1 || !strings.HasSuffix(signals[0].Href, "/contacts") || signals[0].Next != "" {
		t.Fatalf("signals=%+v", signals)
	}
	// The owner email step follows the contact forms.
	contactManager := ui.PlatformCan{Tenants: true, Contacts: true, ManageContacts: true}
	for _, owner := range []platformdomain.Tenant{
		{ID: httpTenantID, Name: "Demo", OwnerState: platformdomain.OwnerNeverSignedIn, OwnerEmailStatus: "failed"},
		{ID: httpTenantID, Name: "Demo", OwnerState: platformdomain.OwnerNeverSignedIn, OwnerEmailStatus: "not_queued"},
	} {
		row := tenantRow{Tenant: owner}
		for _, test := range []struct {
			name         string
			membersLocal bool
			can          ui.PlatformCan
			want         string
		}{
			{"control plane", false, adminCan, "wait for the control plane to send it again or correct the address."},
			{"resend and correct", true, adminCan, "resend it or correct the address in the tenant's contacts."},
			{"resend only", true, contactManager, "resend it from the tenant's contacts."},
			{"read only", true, ui.PlatformCan{Tenants: true, Contacts: true}, ""},
		} {
			signals := tenantSignals(ctx, row, test.membersLocal, test.can)
			if len(signals) != 1 || signals[0].Next != test.want {
				t.Errorf("email status %q, %s: signals=%+v, want next %q", owner.OwnerEmailStatus, test.name, signals, test.want)
			}
		}
	}
}

func TestTheFirstOwnerResendRouteIsGone(t *testing.T) {
	auth, tenancy := platformFakes()
	handler := newStandaloneTestHandler(auth, tenancy, &contactPlatform{})
	url := "http://app.localhost:8080/platform/tenants/" + httpTenantID + "/access-email"
	if rec := request(t, handler, http.MethodPost, url, strings.NewReader(""), session()); rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status=%d", rec.Code)
	}
}

func TestTenantSettingsManageContacts(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.identity.TenantRole = "owner"
	handler := newTestHandler(auth, tenancy, true)
	url := "http://demo.localhost/admin/settings"
	expectPage(t, handler, url, http.StatusOK, "Ada Owner", "dpo@example.test", ">Privacy<", `action="/admin/settings/contacts"`, `action="/admin/settings/contacts/`+httpContactID+`/functions"`, `href="/admin/accounts/`+httpContactID+`"`)
	rec := request(t, handler, http.MethodPost, url+"/contacts", strings.NewReader("email=dpo%40example.test&display_name=Ada&function=privacy"), session())
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/settings?notice=contact-saved" || tenancy.gotActor.UserID != httpUserID {
		t.Fatalf("status=%d location=%q actor=%+v", rec.Code, rec.Header().Get("Location"), tenancy.gotActor)
	}
	if tenancy.contact.Email != "dpo@example.test" || tenancy.contact.DisplayName != "Ada" || len(tenancy.contact.Functions) != 1 {
		t.Fatalf("contact=%+v", tenancy.contact)
	}
	expectPage(t, handler, url+"?notice=contact-saved", http.StatusOK, "The contacts are saved.")
	if rec := request(t, handler, http.MethodPost, url+"/contacts/"+httpContactID+"/functions", strings.NewReader(""), session()); rec.Code != http.StatusSeeOther || tenancy.contactUser != httpContactID || len(tenancy.contact.Functions) != 0 {
		t.Fatalf("withdraw status=%d user=%q contact=%+v", rec.Code, tenancy.contactUser, tenancy.contact)
	}
	for _, test := range []struct {
		err     error
		code    int
		message string
	}{
		{&tenantdomain.ValidationError{Field: "email"}, http.StatusBadRequest, "Enter a complete email address."},
		{&tenantdomain.ValidationError{Field: "functions"}, http.StatusBadRequest, "Choose at least one function."},
		{tenantdomain.ErrConflict, http.StatusConflict, "Another account in this workspace holds that address."},
	} {
		tenancy.contactErr = test.err
		rec := request(t, handler, http.MethodPost, url+"/contacts", strings.NewReader("email=typed%40example.test&function=privacy"), session())
		if body := rec.Body.String(); rec.Code != test.code || !strings.Contains(body, test.message) || !strings.Contains(body, `value="typed@example.test"`) {
			t.Fatalf("err=%v status=%d", test.err, rec.Code)
		}
	}
	tenancy.contactErr = tenantdomain.ErrDeleted
	if rec := request(t, handler, http.MethodPost, url+"/contacts", strings.NewReader("email=a%40example.test&function=privacy"), session()); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "does not allow that") {
		t.Fatalf("deleted status=%d", rec.Code)
	}
	tenancy.contactErr = tenantdomain.ErrNotFound
	if rec := request(t, handler, http.MethodPost, url+"/contacts/"+httpContactID+"/functions", strings.NewReader(""), session()); rec.Code != http.StatusNotFound {
		t.Fatalf("not a contact status=%d", rec.Code)
	}
}

func TestTenantContactsRefuseAMemberAndFollowOwnership(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	url := "http://demo.localhost/admin/settings/contacts"
	if rec := request(t, handler, http.MethodPost, url, strings.NewReader("email=a%40example.test&function=privacy"), session()); rec.Code != http.StatusForbidden || tenancy.contact.Email != "" {
		t.Fatalf("member status=%d contact=%+v", rec.Code, tenancy.contact)
	}
	auth.identity.TenantRole = "owner"
	handler = NewHandler(Options{PlatformAccess: builtinPlatformAccess{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, Development: true,
		Ownership: map[string]string{"tenant": "local", "tenant_domain": "local", "organization": "local", "member": "control_plane", "organization_membership": "local"}})
	if rec := request(t, handler, http.MethodPost, url, strings.NewReader("email=a%40example.test&function=privacy"), session()); rec.Code != http.StatusForbidden || tenancy.contact.Email != "" {
		t.Fatalf("control plane status=%d contact=%+v", rec.Code, tenancy.contact)
	}
	body := get(t, handler, "http://demo.localhost/admin/settings", false).Body.String()
	if !strings.Contains(body, "dpo@example.test") || strings.Contains(body, `action="/admin/settings/contacts`) {
		t.Fatal("contacts are not read only when the control plane owns members")
	}
}

func TestPersonIdentityForm(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.identity.TenantRole = "owner"
	tenancy.accounts = []tenantdomain.Account{
		{TenantID: httpTenantID, UserID: httpUserID, Email: "owner@example.test", TenantRole: tenantdomain.TenantRoleOwner, Status: tenantdomain.StatusActive},
		{TenantID: httpTenantID, UserID: httpContactID, Email: "person@example.test", DisplayName: "Person", TenantRole: tenantdomain.TenantRoleMember, Status: tenantdomain.StatusActive, FirstLoginCompleted: true},
	}
	handler := newTestHandler(auth, tenancy, true)
	url := "http://demo.localhost/admin/accounts/" + httpContactID
	expectPage(t, handler, url, http.StatusOK, `action="/admin/accounts/`+httpContactID+`/identity"`, `value="person@example.test"`, `value="Person"`)
	// An owner edits nobody's identity on their own page, including theirs.
	if body := get(t, handler, "http://demo.localhost/admin/accounts/"+httpUserID, false).Body.String(); strings.Contains(body, "/identity") {
		t.Fatal("identity form offered on one's own page")
	}
	rec := request(t, handler, http.MethodPost, url+"/identity", strings.NewReader("display_name=New&email=new%40example.test"), session())
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/accounts/"+httpContactID+"?notice=identity-saved" {
		t.Fatalf("status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	if tenancy.contactUser != httpContactID || tenancy.identity.Email != "new@example.test" || tenancy.identity.DisplayName != "New" {
		t.Fatalf("user=%q identity=%+v", tenancy.contactUser, tenancy.identity)
	}
	expectPage(t, handler, url+"?notice=identity-saved", http.StatusOK, "The name and address are saved.")
	for _, test := range []struct {
		err     error
		code    int
		message string
	}{
		{&tenantdomain.ValidationError{Field: "email"}, http.StatusBadRequest, "Enter a complete email address."},
		{tenantdomain.ErrConflict, http.StatusConflict, "Another account in this workspace holds that address."},
	} {
		tenancy.contactErr = test.err
		rec := request(t, handler, http.MethodPost, url+"/identity", strings.NewReader("display_name=Typed&email=typed%40example.test"), session())
		if body := rec.Body.String(); rec.Code != test.code || !strings.Contains(body, test.message) || !strings.Contains(body, `value="typed@example.test"`) || !strings.Contains(body, `value="Typed"`) {
			t.Fatalf("err=%v status=%d", test.err, rec.Code)
		}
	}
	tenancy.contactErr = tenantdomain.ErrRefused
	if rec := request(t, handler, http.MethodPost, url+"/identity", strings.NewReader("email=a%40example.test"), session()); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "does not allow that") {
		t.Fatalf("refused status=%d", rec.Code)
	}
	tenancy.contactErr = tenantdomain.ErrForbidden
	if rec := request(t, handler, http.MethodPost, "http://demo.localhost/admin/accounts/"+httpUserID+"/identity", strings.NewReader("email=a%40example.test"), session()); rec.Code != http.StatusForbidden {
		t.Fatalf("self status=%d", rec.Code)
	}
}

func TestPeopleShowASuspendedPersonAsSuspended(t *testing.T) {
	suspended := tenantdomain.Account{Status: tenantdomain.StatusSuspended, FirstLoginCompleted: true}
	if got := peopleStateLabel(suspended); got != "suspended" {
		t.Fatalf("label=%q", got)
	}
	if got := peopleStateLabel(tenantdomain.Account{Status: tenantdomain.StatusActive, FirstLoginCompleted: true}); got != "accepted" {
		t.Fatalf("label=%q", got)
	}
	// The sign-in fact itself does not change.
	if got := signInLabel(suspended); got != "accepted" {
		t.Fatalf("sign-in label=%q", got)
	}
}

func TestSignInLinksThePrivacyNoticeWhenSet(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.identity = authdomain.Identity{}
	auth.resolveErr = authdomain.ErrNotFound
	options := Options{PlatformAccess: builtinPlatformAccess{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, Development: true}
	if body := get(t, NewHandler(options), "http://app.localhost:8080/sign-in", false).Body.String(); strings.Contains(body, "Privacy notice") {
		t.Fatal("privacy notice shown without a URL")
	}
	options.PrivacyNoticeURL = "https://example.com/privacy"
	expectPage(t, NewHandler(options), "http://app.localhost:8080/sign-in", http.StatusOK, `href="https://example.com/privacy"`, "Privacy notice")
}

func TestActivityNamesContactChanges(t *testing.T) {
	names := eventNames{people: map[string]string{httpUserID: "Ada"}}
	ctx := englishContext(t)
	for action, want := range map[tenantdomain.EventAction]string{
		tenantdomain.EventContactDesignated: "The platform operator designated Ada as a contact",
		tenantdomain.EventContactUpdated:    "The platform operator changed the functions of contact Ada",
		tenantdomain.EventContactWithdrawn:  "The platform operator withdrew Ada as a contact",
	} {
		sentence := names.sentence(ctx, tenantdomain.Event{ActorURI: platformActorURI, Action: action, SubjectType: tenantdomain.SubjectAccount, SubjectID: httpUserID})
		if sentence != want {
			t.Fatalf("action=%s sentence=%q", action, sentence)
		}
	}
	for action, want := range map[string]string{
		"tenant.contacts_read":          "Contacts opened",
		"tenant.contact_added":          "Contact added",
		"tenant.owner_added":            "Owner added",
		"tenant.contact_updated":        "Contact functions changed",
		"tenant.contact_corrected":      "Contact corrected",
		"tenant.contact_status_changed": "Contact status changed",
		"tenant.contact_email_resent":   "Contact's access email sent again",
	} {
		if got := platformEventSentence(ctx, platformdomain.Event{Action: action, SubjectID: httpTenantID}); got != want {
			t.Fatalf("action=%s sentence=%q", action, got)
		}
	}
}
