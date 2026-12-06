package httpadapter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// rolesPlatform records the role acts and answers them with actErr.
type rolesPlatform struct {
	fakePlatform
	acts                   []string
	ref, name, description string
	version                int64
	permission             platformdomain.Permission
	granted                bool
	actErr                 error
}

func (p *rolesPlatform) CreateRole(_ context.Context, _ platformdomain.Actor, name, description string) (platformdomain.CustomRole, error) {
	p.acts, p.name, p.description = append(p.acts, "create"), name, description
	return platformdomain.CustomRole{}, p.actErr
}
func (p *rolesPlatform) UpdateRole(_ context.Context, _ platformdomain.Actor, ref string, version int64, name, description string) error {
	p.acts, p.ref, p.version, p.name, p.description = append(p.acts, "update"), ref, version, name, description
	return p.actErr
}
func (p *rolesPlatform) DeleteRole(_ context.Context, _ platformdomain.Actor, ref string) error {
	p.acts, p.ref = append(p.acts, "delete"), ref
	return p.actErr
}
func (p *rolesPlatform) SetRolePermission(_ context.Context, _ platformdomain.Actor, ref string, permission platformdomain.Permission, granted bool) error {
	p.acts, p.ref, p.permission, p.granted = append(p.acts, "permission"), ref, permission, granted
	return p.actErr
}

func TestPlatformRolesPageShowsTheMatrix(t *testing.T) {
	auth, tenancy := platformFakes()
	handler := newStandaloneTestHandler(auth, tenancy, &rolesPlatform{})
	expectPage(t, handler, "http://app.localhost:8080/platform/roles", http.StatusOK,
		"Permission matrix", "Administrator", "Operator", "Support desk", "Built-in", `title="Edits tenant records."`, "1 member",
		"Read tenants", `title="tenants.read"`, `title="Included through Edit tenant records"`, `href="/platform/roles"`,
		`action="/platform/roles/`+httpCustomRole+`/permissions"`, `action="/platform/roles/`+httpCustomRole+`/update"`,
		`name="version" value="2"`, `action="/platform/roles"`, "New role", `aria-label="Edit Support desk"`, `aria-label="Delete Support desk"`)
	body := get(t, handler, "http://app.localhost:8080/platform/roles", false).Body.String()
	// Built-in columns are read-only, and a role a member holds offers no
	// deletion.
	if strings.Contains(body, "/platform/roles/admin") || strings.Contains(body, "/platform/roles/operator") {
		t.Fatal("a built-in role is editable")
	}
	if strings.Contains(body, `action="/platform/roles/`+httpCustomRole+`/delete"`) && !strings.Contains(body, "1 member holds this role") {
		t.Fatal("the deletion of a role in use is not explained")
	}
	cell := func(permission, granted string) *regexp.Regexp {
		return regexp.MustCompile(`name="permission" value="` + permission + `">\s*<input type="hidden" name="granted" value="` + granted + `">`)
	}
	if !cell("tenants.edit", "false").MatchString(body) {
		t.Fatal("an explicit cell does not offer to revoke")
	}
	if !cell("team.read", "true").MatchString(body) {
		t.Fatal("an empty cell does not offer to grant")
	}
	// A permission held only through another one is shown, not offered.
	if strings.Contains(body, `name="permission" value="tenants.read"`) {
		t.Fatal("an included cell offers a button")
	}
	// Cells read as checkboxes: the explicit one checked, the included one
	// checked and locked.
	if !strings.Contains(body, `id="cell-`+httpCustomRole+`-tenants-edit" role="checkbox" aria-checked="true"`) {
		t.Fatal("an explicit cell is not a checked checkbox")
	}
	if !regexp.MustCompile(`role="checkbox" aria-checked="true" aria-disabled="true" aria-label="Read tenants for Support desk \(custom\)"`).MatchString(body) {
		t.Fatal("an included cell is not a locked checked checkbox")
	}
	// No explanatory text is left on the page.
	for _, text := range []string{">Granted</span>\n", ">Grant<", "Not granted", "<code"} {
		if strings.Contains(body, text) {
			t.Fatalf("the page still shows %q", text)
		}
	}
	// A permission the viewer may not set offers no button.
	if strings.Contains(body, `name="permission" value="tenants.delete"`) {
		t.Fatal("a cell beyond the viewer offers a button")
	}
	// Each cell posts through HTMX and swaps the matrix.
	form := regexp.MustCompile(`<form[^>]*action="/platform/roles/` + httpCustomRole + `/permissions"[^>]*>`).FindString(body)
	if !strings.Contains(form, `hx-post="/platform/roles/`+httpCustomRole+`/permissions"`) || !strings.Contains(form, `hx-target="#role-matrix"`) || !strings.Contains(form, `hx-swap="outerHTML"`) {
		t.Fatalf("cell form=%q", form)
	}
	if !strings.Contains(body, `id="cell-`+httpCustomRole+`-tenants-edit"`) {
		t.Fatal("a cell button has no stable id")
	}
	// A custom role named like a built-in one cannot pass for it.
	if !strings.Contains(body, "Support desk (custom)") {
		t.Fatal("a custom role is not marked as custom")
	}
}

func TestPlatformRolesFiltersStayInTheURL(t *testing.T) {
	auth, tenancy := platformFakes()
	handler := newStandaloneTestHandler(auth, tenancy, &rolesPlatform{})
	for _, fragment := range []bool{false, true} {
		response := get(t, handler, "http://app.localhost:8080/platform/roles?resource=team&role=custom:"+httpCustomRole, fragment)
		assertDocumentShape(t, response, fragment)
		body := response.Body.String()
		if response.Code != http.StatusOK || !strings.Contains(body, "Read the platform team") || strings.Contains(body, "Read tenants") {
			t.Fatalf("fragment=%v: the resource filter is not applied", fragment)
		}
		if !strings.Contains(body, `<option value="team" selected`) || !strings.Contains(body, `<option value="custom:`+httpCustomRole+`" selected`) {
			t.Fatalf("fragment=%v: the filters are not selected", fragment)
		}
		if strings.Contains(body, ` for Administrator"`) || !strings.Contains(body, ` for Support desk (custom)"`) {
			t.Fatalf("fragment=%v: the role filter is not applied", fragment)
		}
	}
	// An unknown filter shows everything.
	body := get(t, handler, "http://app.localhost:8080/platform/roles?resource=nope&role=owner", false).Body.String()
	if !strings.Contains(body, "Read tenants") || !strings.Contains(body, "Read the platform team") {
		t.Fatal("an unknown filter hides rows")
	}
}

func TestPlatformRolesReadOnlyWithoutRolesManage(t *testing.T) {
	access := roleAccess{"reader": {platformdomain.PermissionTeamRead}}
	for _, fragment := range []bool{false, true} {
		auth, tenancy := staffFakes("reader")
		handler := newStaffHandler(auth, tenancy, access, &fakePluginHost{})
		response := serve(handler, platformRequest(http.MethodGet, "/platform/roles", nil, fragment))
		body := response.Body.String()
		if response.Code != http.StatusOK || !strings.Contains(body, "Support desk") {
			t.Fatalf("reader fragment=%v: status %d", fragment, response.Code)
		}
		if strings.Contains(body, `method="post" action="/platform/roles`) {
			t.Fatalf("reader fragment=%v is offered a role form", fragment)
		}
	}
}

func TestPlatformRoleActs(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &rolesPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	base := "/platform/roles/" + httpCustomRole
	for _, test := range []struct {
		path, form, location string
	}{
		{"/platform/roles", "name=Support&description=Reads", "/platform/roles?notice=role-created"},
		{base + "/update", "name=Readers&version=2&resource=team", "/platform/roles?notice=role-updated&resource=team"},
		{base + "/permissions", "permission=tenants.read&granted=false&role=custom:" + httpCustomRole, "/platform/roles?notice=permission-changed&role=custom%3A" + httpCustomRole},
		{base + "/delete", "resource=nope&role=owner", "/platform/roles?notice=role-deleted"},
	} {
		for _, fragment := range []bool{false, true} {
			response := postTeam(t, handler, test.path, test.form, fragment)
			if response.Code != http.StatusSeeOther || response.Header().Get("Location") != test.location {
				t.Fatalf("%s fragment=%v: %d %q", test.path, fragment, response.Code, response.Header().Get("Location"))
			}
		}
	}
	if platform.ref != "custom:"+httpCustomRole || platform.version != 2 || platform.permission != platformdomain.PermissionTenantsRead || platform.granted {
		t.Fatalf("acts %+v", platform)
	}
	for _, form := range []string{"name=Readers", "name=Readers&version=two"} {
		if response := postTeam(t, handler, base+"/update", form, false); response.Code != http.StatusBadRequest {
			t.Fatalf("update %q: %d", form, response.Code)
		}
	}
	if response := postTeam(t, handler, base+"/permissions", "permission=tenants.read&granted=yes", false); response.Code != http.StatusBadRequest {
		t.Fatalf("a malformed state: %d", response.Code)
	}
}

func TestPlatformRoleActsExplainRefusals(t *testing.T) {
	auth, tenancy := platformFakes()
	for _, test := range []struct {
		err     error
		path    string
		status  int
		message string
	}{
		{platformdomain.ErrRoleInUse, "/delete", http.StatusConflict, "Members still hold this role"},
		{platformdomain.ErrStale, "/permissions", http.StatusConflict, "This role changed since the page was loaded"},
		{platformdomain.ErrConflict, "/update", http.StatusConflict, "Another role already has this name"},
		{platformdomain.ErrRefused, "/permissions", http.StatusConflict, "Built-in roles are fixed"},
		{&platformdomain.ValidationError{Field: "name", Message: "is a built-in role"}, "/update", http.StatusBadRequest, "built-in role&#39;s"},
		{&platformdomain.ValidationError{Field: "name", Message: "is too long"}, "/update", http.StatusBadRequest, "at most 64 characters"},
		{&platformdomain.ValidationError{Field: "permission", Message: "is not in the platform catalog"}, "/permissions", http.StatusBadRequest, "not in the platform catalog"},
	} {
		handler := newStandaloneTestHandler(auth, tenancy, &rolesPlatform{actErr: test.err})
		for _, fragment := range []bool{false, true} {
			response := postTeam(t, handler, "/platform/roles/"+httpCustomRole+test.path, "name=Mine&version=2&permission=tenants.read&granted=true&resource=team", fragment)
			assertDocumentShape(t, response, fragment)
			body := response.Body.String()
			if response.Code != test.status || !strings.Contains(body, test.message) || !strings.Contains(body, `role="alert"`) {
				t.Fatalf("%v fragment=%v: %d", test.err, fragment, response.Code)
			}
			if !strings.Contains(body, `<option value="team" selected`) {
				t.Fatalf("%v fragment=%v: the filters are lost", test.err, fragment)
			}
		}
	}
	// What was typed comes back in the form it was typed in.
	handler := newStandaloneTestHandler(auth, tenancy, &rolesPlatform{actErr: platformdomain.ErrConflict})
	body := postTeam(t, handler, "/platform/roles/"+httpCustomRole+"/update", "name=Taken&version=2", false).Body.String()
	if !strings.Contains(body, `value="Taken"`) {
		t.Fatal("the typed name is lost")
	}
	for _, err := range []error{platformdomain.ErrForbidden, platformdomain.ErrNotFound} {
		handler := newStandaloneTestHandler(auth, tenancy, &rolesPlatform{actErr: err})
		if response := postTeam(t, handler, "/platform/roles/"+httpCustomRole+"/delete", "", false); response.Code == http.StatusSeeOther || strings.Contains(response.Body.String(), `role="alert"`) {
			t.Fatalf("%v: %d", err, response.Code)
		}
	}
}

func TestPlatformTeamOffersCustomRoles(t *testing.T) {
	auth, tenancy := platformFakes()
	handler := newStandaloneTestHandler(auth, tenancy, &teamPlatform{})
	body := get(t, handler, "http://app.localhost:8080/platform/team", false).Body.String()
	if !strings.Contains(body, `value="custom:`+httpCustomRole+`"`) || !strings.Contains(body, "Support desk") {
		t.Fatal("the team page does not offer the custom role")
	}
	// The add form selects the operator, not the last role listed.
	checked := regexp.MustCompile(`<input type="radio" name="role" value="([^"]+)" required checked`).FindStringSubmatch(body)
	if checked == nil || checked[1] != platformdomain.RoleOperator {
		t.Fatalf("checked=%v", checked)
	}
}

// postCell posts a matrix cell the way HTMX does.
func postCell(t *testing.T, handler http.Handler, form string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://app.localhost:8080/platform/roles/"+httpCustomRole+"/permissions", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "role-matrix")
	req.AddCookie(session())
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestPlatformRoleCellAnswersTheMatrix(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &rolesPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	response := postCell(t, handler, "permission=tenants.read&granted=true&resource=tenants")
	body := response.Body.String()
	if response.Code != http.StatusOK || !strings.HasPrefix(strings.TrimSpace(body), `<section id="role-matrix"`) || strings.Contains(body, `id="main-content"`) {
		t.Fatalf("cell: %d %.200s", response.Code, body)
	}
	// The edit forms in the headers come back with the role's version as the
	// cell act left it.
	if !strings.Contains(body, `action="/platform/roles/`+httpCustomRole+`/update"`) || !strings.Contains(body, `name="version" value="2"`) {
		t.Fatal("the cell answer lacks the edit form")
	}
	// The new state of the cell is its own confirmation.
	if strings.Contains(body, `role="status"`) || strings.Contains(body, "Read the platform team") {
		t.Fatal("the matrix carries a notice or lost its filter")
	}
	if !platform.granted || platform.permission != platformdomain.PermissionTenantsRead {
		t.Fatalf("act %+v", platform)
	}
	// A refusal HTMX can show is answered in the matrix, with 200.
	platform.actErr = platformdomain.ErrStale
	response = postCell(t, handler, "permission=tenants.read&granted=false")
	if body := response.Body.String(); response.Code != http.StatusOK || !strings.Contains(body, `role="alert"`) || !strings.Contains(body, "This role changed") || strings.Contains(body, `role="status"`) {
		t.Fatalf("refused cell: %d", response.Code)
	}
	// A role widened beyond the viewer, or deleted, is named in the matrix too.
	for err, message := range map[error]string{platformdomain.ErrForbidden: "You may not change this role any more", platformdomain.ErrNotFound: "This role no longer exists"} {
		platform.actErr = err
		response := postCell(t, handler, "permission=tenants.read&granted=false")
		if body := response.Body.String(); response.Code != http.StatusOK || !strings.Contains(body, `role="alert"`) || !strings.Contains(body, message) {
			t.Fatalf("%v cell: %d", err, response.Code)
		}
	}
	// A viewer who may no longer read the roles gets the page reloaded.
	access := roleAccess{"manager": {platformdomain.PermissionRolesManage}}
	staff, staffTenancy := staffFakes("manager")
	refused := postCell(t, newStaffHandler(staff, staffTenancy, access, &fakePluginHost{}), "permission=tenants.read&granted=false")
	if refused.Code != http.StatusForbidden || refused.Header().Get("HX-Refresh") != "true" {
		t.Fatalf("a viewer without team.read: %d %q", refused.Code, refused.Header().Get("HX-Refresh"))
	}
}

func TestPlatformRoleActsPassABuiltinReferenceThrough(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &rolesPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	postTeam(t, handler, "/platform/roles/"+platformdomain.RoleAdmin+"/permissions", "permission=tenants.read&granted=false", false)
	if platform.ref != platformdomain.RoleAdmin {
		t.Fatalf("ref=%q", platform.ref)
	}
}
