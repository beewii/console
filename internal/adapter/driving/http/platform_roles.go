package httpadapter

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/a-h/templ"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// roleForm holds what was typed in a role form after a refusal. Open marks a
// create or edit form, whose dialog opens again with the refusal; Ref is the
// role an edit form was for, empty for the create form.
type roleForm struct {
	Open                   bool
	Ref, Name, Description string
}

type rolesPageState struct {
	// Columns are every role of the matrix: Shown those the role filter
	// keeps, and Permissions the rows the resource filter keeps.
	Columns, Shown []platformdomain.RoleColumn
	Permissions    []platformdomain.Permission
	Resources      []string
	// Resource and Role are the filters, each empty when unset.
	Resource, Role string
	// Manage says whether the viewer holds roles.manage; a column they may
	// not change stays read-only even then.
	Manage        bool
	Notice, Error string
	Form          roleForm
	// Cell marks the matrix answered alone to a cell posted through HTMX,
	// which then carries the refusal itself.
	Cell bool
}

// filterQuery carries the matrix filters through a role act, dropping a
// value that names no resource or no role reference.
func filterQuery(resource, role string) url.Values {
	query := url.Values{}
	if slices.Contains(permissionResources(), resource) {
		query.Set("resource", resource)
	}
	if _, custom := platformdomain.CustomRoleID(role); custom || platformdomain.IsBuiltinRole(role) {
		query.Set("role", role)
	}
	return query
}

// permissionResources are the resources of the catalog, in its order.
func permissionResources() []string {
	var resources []string
	for _, permission := range platformdomain.Permissions() {
		if name := platformdomain.PermissionResource(permission); !slices.Contains(resources, name) {
			resources = append(resources, name)
		}
	}
	return resources
}

func (h *handler) rolesPage(r *http.Request, resource, role string) (rolesPageState, error) {
	columns, err := h.platform.RoleMatrix(r.Context(), h.platformActor(r))
	if err != nil {
		return rolesPageState{}, err
	}
	state := rolesPageState{Columns: columns, Resources: permissionResources(), Manage: h.platformCan(r, platformdomain.PermissionRolesManage), Notice: r.URL.Query().Get("notice")}
	// An unknown filter value is dropped, so a stale link shows everything.
	if slices.Contains(state.Resources, resource) {
		state.Resource = resource
	}
	for _, column := range columns {
		if column.Ref == role {
			state.Role = role
		}
	}
	for _, permission := range platformdomain.Permissions() {
		if state.Resource == "" || platformdomain.PermissionResource(permission) == state.Resource {
			state.Permissions = append(state.Permissions, permission)
		}
	}
	for _, column := range columns {
		if state.Role == "" || column.Ref == state.Role {
			state.Shown = append(state.Shown, column)
		}
	}
	return state, nil
}

func (h *handler) renderRoles(w http.ResponseWriter, r *http.Request, status int, state rolesPageState) {
	ctx := r.Context()
	h.renderPlatform(w, r, status, h.platformShell(r, "roles", t(ctx, "nav.roles"), ui.Crumb{Label: t(ctx, "nav.roles")}), platformRolesMain(state))
}

// platformRoles shows every platform role against every permission, the
// built-in ones read-only. The filters are in the URL, so a filtered matrix
// can be linked and reloaded.
func (h *handler) platformRoles(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	state, err := h.rolesPage(r, query.Get("resource"), query.Get("role"))
	if err != nil {
		h.platformFailure(w, r, "read platform roles", err)
		return
	}
	h.renderRoles(w, r, http.StatusOK, state)
}

// roleRefusal names an answer the roles page can explain. Every other error
// goes to platformFailure.
func roleRefusal(ctx context.Context, err error) (int, string) {
	var validation *platformdomain.ValidationError
	switch {
	case errors.As(err, &validation) && validation.Field == "name" && validation.Message == "is a built-in role":
		return http.StatusBadRequest, t(ctx, "platform.roles.name_builtin")
	case errors.As(err, &validation) && validation.Field == "name":
		return http.StatusBadRequest, t(ctx, "platform.roles.name_invalid", platformdomain.MaxRoleNameLength)
	case errors.As(err, &validation) && validation.Field == "description":
		return http.StatusBadRequest, t(ctx, "platform.roles.description_invalid", platformdomain.MaxRoleDescriptionLength)
	case errors.As(err, &validation) && validation.Field == "permission":
		return http.StatusBadRequest, t(ctx, "platform.roles.permission_unknown")
	case errors.Is(err, platformdomain.ErrConflict):
		return http.StatusConflict, t(ctx, "platform.roles.name_taken")
	case errors.Is(err, platformdomain.ErrRoleInUse):
		return http.StatusConflict, t(ctx, "platform.roles.in_use")
	case errors.Is(err, platformdomain.ErrStale):
		return http.StatusConflict, t(ctx, "platform.roles.stale")
	case errors.Is(err, platformdomain.ErrRefused):
		return http.StatusConflict, t(ctx, "platform.roles.builtin")
	}
	return 0, ""
}

// finishRoleAct answers one role act: back to the matrix, its filters kept,
// with a notice, or the page again with the refusal and what was typed. A
// refused permission or a role since deleted shows the plain refusal. A cell
// posted through HTMX gets the matrix, whose edit forms carry the role's new
// version, with its refusal named inside and 200: HTMX swaps a successful
// answer only. Its new state is its own confirmation.
func (h *handler) finishRoleAct(w http.ResponseWriter, r *http.Request, err error, notice string, form roleForm) {
	resource, role := r.PostFormValue("resource"), r.PostFormValue("role")
	if cell := isHTMX(r) && r.Header.Get("HX-Target") == "role-matrix"; cell {
		_, message := roleRefusal(r.Context(), err)
		switch {
		case message != "":
		case errors.Is(err, platformdomain.ErrForbidden):
			message = t(r.Context(), "platform.roles.cell_forbidden")
		case errors.Is(err, platformdomain.ErrNotFound):
			message = t(r.Context(), "platform.roles.cell_gone")
		case err != nil:
			h.platformFailure(w, r, "change platform role", err)
			return
		}
		state, readErr := h.rolesPage(r, resource, role)
		if readErr != nil {
			// The viewer may no longer read the roles: reload the page, which
			// names the refusal.
			w.Header().Set("HX-Refresh", "true")
			h.platformFailure(w, r, "read platform roles", readErr)
			return
		}
		state.Cell, state.Error = true, message
		h.render(w, r, http.StatusOK, roleMatrix(state))
		return
	}
	if err == nil {
		query := filterQuery(resource, role)
		query.Set("notice", notice)
		http.Redirect(w, r, "/platform/roles?"+query.Encode(), http.StatusSeeOther)
		return
	}
	status, message := roleRefusal(r.Context(), err)
	if message == "" {
		h.platformFailure(w, r, "change platform role", err)
		return
	}
	state, readErr := h.rolesPage(r, resource, role)
	if readErr != nil {
		h.platformFailure(w, r, "read platform roles", readErr)
		return
	}
	state.Notice, state.Error, state.Form = "", message, form
	h.renderRoles(w, r, status, state)
}

func (h *handler) parsePlatformRoleForm(w http.ResponseWriter, r *http.Request) bool {
	if err := r.ParseForm(); err != nil {
		h.platformFailure(w, r, "parse platform role form", &platformdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return false
	}
	return true
}

// roleRef is the reference of the role the path names: a built-in reference
// as it is, which the service refuses, else the custom role of that ID.
func roleRef(r *http.Request) string {
	if id := r.PathValue("roleID"); platformdomain.IsBuiltinRole(id) {
		return id
	}
	return "custom:" + r.PathValue("roleID")
}

func (h *handler) platformCreateRole(w http.ResponseWriter, r *http.Request) {
	if !h.parsePlatformRoleForm(w, r) {
		return
	}
	form := roleForm{Open: true, Name: r.PostFormValue("name"), Description: r.PostFormValue("description")}
	_, err := h.platform.CreateRole(r.Context(), h.platformActor(r), form.Name, form.Description)
	h.finishRoleAct(w, r, err, "role-created", form)
}

// platformUpdateRole renames a role only when the form showed its current
// definition, so a change made meanwhile is never overwritten unseen.
func (h *handler) platformUpdateRole(w http.ResponseWriter, r *http.Request) {
	if !h.parsePlatformRoleForm(w, r) {
		return
	}
	form := roleForm{Open: true, Ref: roleRef(r), Name: r.PostFormValue("name"), Description: r.PostFormValue("description")}
	version, err := strconv.ParseInt(r.PostFormValue("version"), 10, 64)
	if err != nil {
		h.platformFailure(w, r, "parse platform role form", &platformdomain.ValidationError{Field: "version", Message: "must be an integer"})
		return
	}
	err = h.platform.UpdateRole(r.Context(), h.platformActor(r), form.Ref, version, form.Name, form.Description)
	h.finishRoleAct(w, r, err, "role-updated", form)
}

func (h *handler) platformDeleteRole(w http.ResponseWriter, r *http.Request) {
	if !h.parsePlatformRoleForm(w, r) {
		return
	}
	err := h.platform.DeleteRole(r.Context(), h.platformActor(r), roleRef(r))
	h.finishRoleAct(w, r, err, "role-deleted", roleForm{})
}

// platformSetRolePermission sets one cell of the matrix to the state the
// form asks for, so sending the same form twice changes nothing more.
func (h *handler) platformSetRolePermission(w http.ResponseWriter, r *http.Request) {
	if !h.parsePlatformRoleForm(w, r) {
		return
	}
	var granted bool
	switch r.PostFormValue("granted") {
	case "true":
		granted = true
	case "false":
	default:
		h.platformFailure(w, r, "parse platform role form", &platformdomain.ValidationError{Field: "granted", Message: "must be true or false"})
		return
	}
	err := h.platform.SetRolePermission(r.Context(), h.platformActor(r), roleRef(r), platformdomain.Permission(r.PostFormValue("permission")), granted)
	h.finishRoleAct(w, r, err, "permission-changed", roleForm{})
}

// cellKind is what a matrix cell shows.
type cellKind int

const (
	cellNone cellKind = iota
	// cellGranted is a permission the role grants itself, whether or not
	// another one implies it too.
	cellGranted
	// cellIncluded is a permission the role holds only through another one.
	cellIncluded
)

func cellKindOf(column platformdomain.RoleColumn, permission platformdomain.Permission) cellKind {
	switch {
	case column.Explicit[permission]:
		return cellGranted
	case len(column.Through[permission]) > 0:
		return cellIncluded
	}
	return cellNone
}

// cellClass draws a cell as a checkbox: filled when granted, dashed when
// included, faded when locked for a viewer who may change other cells.
func cellClass(kind cellKind, locked bool) string {
	class := "relative inline-flex size-4 items-center justify-center rounded-[4px] border align-middle transition-colors after:absolute after:-inset-2 "
	switch kind {
	case cellGranted:
		class += "border-primary bg-primary text-primary-foreground"
	case cellIncluded:
		class += "border-dashed border-muted-foreground/60 text-muted-foreground"
	default:
		class += "border-input bg-background"
	}
	if locked {
		class += " opacity-50"
	}
	return class
}

// cellHint says through which permissions a cell is held, empty when none.
func cellHint(ctx context.Context, column platformdomain.RoleColumn, permission platformdomain.Permission) string {
	if through := column.Through[permission]; len(through) > 0 {
		return impliedLabel(ctx, through)
	}
	return ""
}

// titleAttribute is a title attribute, or none for an empty value.
func titleAttribute(value string) templ.Attributes {
	if value == "" {
		return nil
	}
	return templ.Attributes{"title": value}
}

// withAttributes adds attributes to a component's own, such as a trigger's.
func withAttributes(base, extra templ.Attributes) templ.Attributes {
	merged := make(templ.Attributes, len(base)+len(extra))
	maps.Copy(merged, base)
	maps.Copy(merged, extra)
	return merged
}

// cellID identifies a cell's button, so HTMX gives it the focus back after
// the matrix is swapped.
func cellID(column platformdomain.RoleColumn, permission platformdomain.Permission) string {
	return "cell-" + column.Role.ID + "-" + strings.ReplaceAll(string(permission), ".", "-")
}

// permissionLabel names a permission in the viewer's language.
func permissionLabel(ctx context.Context, permission platformdomain.Permission) string {
	return t(ctx, "platform.permission."+string(permission))
}

// impliedLabel says through which explicit permissions a cell is held.
func impliedLabel(ctx context.Context, through []platformdomain.Permission) string {
	labels := make([]string, 0, len(through))
	for _, permission := range through {
		labels = append(labels, permissionLabel(ctx, permission))
	}
	return t(ctx, "platform.roles.through", joinLabels(ctx, labels))
}

// joinLabels lists labels with the catalog's list separator.
func joinLabels(ctx context.Context, labels []string) string {
	joined := ""
	for i, label := range labels {
		if i > 0 {
			joined += t(ctx, "platform.roles.list_separator")
		}
		joined += label
	}
	return joined
}

// roleColumnLabel names a matrix column.
func roleColumnLabel(ctx context.Context, column platformdomain.RoleColumn) string {
	return platformRoleLabel(ctx, column.Ref, column.Name)
}

// formFor returns what was typed in the form of ref after a refusal, or the
// role's current definition.
func (s rolesPageState) formFor(column platformdomain.RoleColumn) roleForm {
	if s.Error != "" && s.Form.Open && s.Form.Ref == column.Ref {
		return s.Form
	}
	return roleForm{Ref: column.Ref, Name: column.Role.Name, Description: column.Role.Description}
}

// createForm returns what was typed in the create form after a refusal.
func (s rolesPageState) createForm() roleForm {
	if s.Form.Open && s.Form.Ref == "" {
		return s.Form
	}
	return roleForm{}
}
