package httpadapter

import (
	"context"
	"errors"
	"net/http"

	authdomain "github.com/beewii/console/internal/core/auth/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

// actorFromRequest builds the tenancy actor from the tenant resolved by
// dispatch and the identity resolved by requireAuth. A tenant role the tenancy
// vocabulary does not recognize becomes a plain member, so a stored value that
// escaped the database check constraint grants nothing.
func actorFromRequest(r *http.Request) tenantdomain.Actor {
	tenant, identity := tenantFromRequest(r), identityFromRequest(r)
	role, err := tenantdomain.ParseTenantRole(identity.TenantRole)
	if err != nil {
		role = tenantdomain.TenantRoleMember
	}
	requestID, _ := r.Context().Value(requestIDKey).(string)
	return tenantdomain.Actor{RequestID: requestID, TenantID: tenant.ID, UserID: identity.ID, TenantRole: role}
}

func organizationAccessFromRequest(r *http.Request) tenantdomain.OrganizationAccess {
	access, _ := r.Context().Value(organizationAccessKey).(tenantdomain.OrganizationAccess)
	return access
}

// requirePermission gates a tenant-scoped route. The service checks the same
// permission again before it touches the store, so a route registered without
// this wrapper still cannot mutate anything.
func (h *handler) requirePermission(permission tenantdomain.Permission, next http.HandlerFunc) http.HandlerFunc {
	return h.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !actorFromRequest(r).TenantRole.Permits(permission) {
			h.renderPageOrFragment(w, r, http.StatusForbidden, forbiddenAdminPage(), forbiddenAdminMain())
			return
		}
		next(w, r)
	})
}

// requireOrganizationPermission resolves the organization through the same
// membership-scoped lookup every organization route uses. A tenant owner
// without a membership therefore gets the ordinary 404, not an exception.
func (h *handler) requireOrganizationPermission(permission tenantdomain.Permission, next http.HandlerFunc) http.HandlerFunc {
	return h.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		tenant, identity := tenantFromRequest(r), identityFromRequest(r)
		access, err := h.tenancy.ResolveAccessibleOrganization(r.Context(), tenant.ID, identity.ID, r.PathValue("organizationSlug"))
		if err != nil {
			h.tenancyFailure(w, r, "resolve organization", err)
			return
		}
		if !access.Role.Permits(permission) {
			h.renderPageOrFragment(w, r, http.StatusForbidden, forbiddenAdminPage(), forbiddenAdminMain())
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), organizationAccessKey, access)))
	})
}

// requireConsoleWrites runs after authentication and before the permission
// check, so a read-only console reports who owns the resource instead of
// looking like a missing privilege.
func (h *handler) requireConsoleWrites(resource string, next http.HandlerFunc) http.HandlerFunc {
	return h.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !h.localResource(resource) {
			h.renderPageOrFragment(w, r, http.StatusForbidden, controlPlanePage(), controlPlaneMain())
			return
		}
		next(w, r)
	})
}

// tenancyFailure maps the tenancy sentinels to responses once, so every console
// route reports a refused permission, a missing record, and a refused last
// owner the same way.
func (h *handler) tenancyFailure(w http.ResponseWriter, r *http.Request, operation string, err error) {
	var validation *tenantdomain.ValidationError
	switch {
	case errors.Is(err, tenantdomain.ErrNotFound), errors.Is(err, authdomain.ErrNotFound):
		h.notFound(w, r)
	case errors.Is(err, tenantdomain.ErrForbidden):
		h.renderPageOrFragment(w, r, http.StatusForbidden, forbiddenAdminPage(), forbiddenAdminMain())
	case errors.Is(err, tenantdomain.ErrLastOwner):
		people := actorFromRequest(r).TenantRole.Permits(tenantdomain.PermissionManageAccounts)
		h.renderPageOrFragment(w, r, http.StatusConflict, lastOwnerPage(people), lastOwnerMain(people))
	case errors.Is(err, tenantdomain.ErrMemberLimit):
		h.renderPageOrFragment(w, r, http.StatusConflict, memberLimitPage(), memberLimitMain())
	case errors.Is(err, tenantdomain.ErrConflict):
		h.renderPageOrFragment(w, r, http.StatusConflict, conflictPage(), conflictMain())
	case errors.Is(err, tenantdomain.ErrDeleted), errors.Is(err, tenantdomain.ErrRefused):
		h.renderPageOrFragment(w, r, http.StatusConflict, refusedPage(), refusedMain())
	case errors.As(err, &validation):
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
	default:
		h.logger.ErrorContext(r.Context(), operation, "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
	}
}
