package httpadapter

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// teamForm holds what was typed in the add form after a refusal.
type teamForm struct{ Email, Role string }

type teamPageState struct {
	Members []platformdomain.Member
	Events  []platformdomain.TeamEvent
	// Roles are the roles the viewer may assign, change or revoke, none
	// without team.manage: a control is shown only on a grant they may touch.
	Roles  []platformdomain.AssignableRole
	Notice string
	Error  string
	Form   teamForm
}

func (h *handler) teamPage(r *http.Request) (teamPageState, error) {
	actor := h.platformActor(r)
	members, err := h.platform.Team(r.Context(), actor)
	if err != nil {
		return teamPageState{}, err
	}
	events, err := h.platform.TeamEvents(r.Context(), actor)
	if err != nil {
		return teamPageState{}, err
	}
	roles, err := h.platform.AssignableRoles(r.Context(), actor)
	if err != nil {
		return teamPageState{}, err
	}
	return teamPageState{Members: members, Events: events, Roles: roles, Notice: r.URL.Query().Get("notice")}, nil
}

func (h *handler) renderTeam(w http.ResponseWriter, r *http.Request, status int, state teamPageState) {
	ctx := r.Context()
	h.renderPlatform(w, r, status, h.platformShell(r, "team", t(ctx, "nav.team"), ui.Crumb{Label: t(ctx, "nav.team")}), platformTeamMain(state))
}

// platformTeam names the platform staff and the source of each grant.
func (h *handler) platformTeam(w http.ResponseWriter, r *http.Request) {
	state, err := h.teamPage(r)
	if err != nil {
		h.platformFailure(w, r, "read platform team", err)
		return
	}
	h.renderTeam(w, r, http.StatusOK, state)
}

// teamRefusal names an answer the team page can explain. Every other error
// goes to platformFailure.
func teamRefusal(ctx context.Context, err error) (int, string) {
	var validation *platformdomain.ValidationError
	switch {
	case errors.As(err, &validation) && validation.Field == "email":
		return http.StatusBadRequest, t(ctx, "contact.email_invalid")
	case errors.As(err, &validation) && validation.Field == "role":
		return http.StatusBadRequest, t(ctx, "platform.team.role_required")
	case errors.As(err, &validation) && validation.Field == "confirm":
		return http.StatusBadRequest, t(ctx, "platform.team.confirm_mismatch")
	case errors.Is(err, platformdomain.ErrLastAdmin):
		return http.StatusConflict, t(ctx, "platform.team.last_admin")
	case errors.Is(err, platformdomain.ErrConflict):
		return http.StatusConflict, t(ctx, "platform.team.already_member")
	case errors.Is(err, platformdomain.ErrRefused):
		return http.StatusConflict, t(ctx, "platform.team.read_only")
	case errors.Is(err, platformdomain.ErrStale):
		return http.StatusConflict, t(ctx, "platform.roles.stale")
	}
	return 0, ""
}

// finishTeamAct answers one team act: back to the page with a notice, or the
// page again with the refusal and what was typed. An act on the actor's own
// grant may take every platform page away from them, so it lands on the
// workspace choice, which links the platform page they may still open. A
// refused permission shows the plain refusal: the store may have found the
// actor demoted, and the roster is no longer theirs to read.
func (h *handler) finishTeamAct(w http.ResponseWriter, r *http.Request, err error, notice string, form teamForm) {
	if err == nil {
		if target := r.PathValue("principalID"); target != "" && target == identityFromRequest(r).PrincipalID {
			http.Redirect(w, r, "/tenants", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/platform/team?notice="+url.QueryEscape(notice), http.StatusSeeOther)
		return
	}
	status, message := teamRefusal(r.Context(), err)
	if message == "" || errors.Is(err, platformdomain.ErrForbidden) {
		h.platformFailure(w, r, "change platform team", err)
		return
	}
	state, readErr := h.teamPage(r)
	if readErr != nil {
		h.platformFailure(w, r, "read platform team", readErr)
		return
	}
	state.Notice, state.Error, state.Form = "", message, form
	h.renderTeam(w, r, status, state)
}

func (h *handler) parsePlatformTeamForm(w http.ResponseWriter, r *http.Request) bool {
	if err := r.ParseForm(); err != nil {
		h.platformFailure(w, r, "parse platform team form", &platformdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return false
	}
	return true
}

func (h *handler) platformAddMember(w http.ResponseWriter, r *http.Request) {
	if !h.parsePlatformTeamForm(w, r) {
		return
	}
	form := teamForm{Email: r.PostFormValue("email"), Role: r.PostFormValue("role")}
	err := h.platform.AddMember(r.Context(), h.platformActor(r), form.Email, form.Role)
	h.finishTeamAct(w, r, err, "member-added", form)
}

func (h *handler) platformChangeMemberRole(w http.ResponseWriter, r *http.Request) {
	if !h.parsePlatformTeamForm(w, r) {
		return
	}
	err := h.platform.ChangeMemberRole(r.Context(), h.platformActor(r), r.PathValue("principalID"), r.PostFormValue("role"))
	h.finishTeamAct(w, r, err, "role-changed", teamForm{})
}

// platformRevokeMember revokes only when the form repeats the member's
// address, which the store compares under its lock.
func (h *handler) platformRevokeMember(w http.ResponseWriter, r *http.Request) {
	if !h.parsePlatformTeamForm(w, r) {
		return
	}
	err := h.platform.RevokeMember(r.Context(), h.platformActor(r), r.PathValue("principalID"), r.PostFormValue("confirm"))
	h.finishTeamAct(w, r, err, "member-revoked", teamForm{})
}

// platformRoleLabel names a platform role: a built-in one in the viewer's
// language, a custom one by its name marked as custom, so that a role named
// like a built-in one cannot pass for it, and any other by its reference.
func platformRoleLabel(ctx context.Context, role, name string) string {
	switch {
	case role == platformdomain.RoleAdmin:
		return t(ctx, "platform.role.admin")
	case role == platformdomain.RoleOperator:
		return t(ctx, "platform.role.operator")
	case name != "":
		return t(ctx, "platform.role.custom", name)
	}
	return role
}

// teamSourceLabel says where a grant comes from.
func teamSourceLabel(ctx context.Context, source string) string {
	switch source {
	case platformdomain.SourceConfig:
		return t(ctx, "platform.team.source.config")
	case platformdomain.SourceIdP:
		return t(ctx, "platform.team.source.idp")
	}
	return t(ctx, "platform.team.source.console")
}

// teamEventSentence says what a platform_member record did to whom. A
// subject since deleted is a former member.
func teamEventSentence(ctx context.Context, event platformdomain.TeamEvent) string {
	subject := displayOr(event.Subject, t(ctx, "platform.team.no_address"))
	if event.SubjectGone {
		subject = t(ctx, "platform.team.former_member")
	}
	switch event.Action {
	case platformdomain.ActionMemberGranted:
		return t(ctx, "platform.team.event.granted", subject)
	case platformdomain.ActionMemberRoleChanged:
		return t(ctx, "platform.team.event.role_changed", subject)
	case platformdomain.ActionMemberRevoked:
		return t(ctx, "platform.team.event.revoked", subject)
	case "platform_member.configured":
		return t(ctx, "platform.team.event.configured", subject)
	case "platform_member.unconfigured":
		return t(ctx, "platform.team.event.unconfigured", subject)
	case "platform_member.idp_granted":
		return t(ctx, "platform.team.event.idp_granted", subject)
	case "platform_member.idp_revoked":
		return t(ctx, "platform.team.event.idp_revoked", subject)
	case "platform_member.folded":
		// The folded principal is gone; the one who signed in is the actor.
		return t(ctx, "platform.team.event.folded", displayOr(event.Actor, t(ctx, "platform.team.former_member")))
	}
	return event.Action
}

// grantorLabel names who made a console grant: a grantor still listed may
// have no address, one since deleted is a former member.
func grantorLabel(ctx context.Context, grant platformdomain.Grant) string {
	if grant.GrantorGone {
		return t(ctx, "platform.team.former_member")
	}
	return displayOr(grant.GrantedBy, t(ctx, "platform.team.no_address"))
}

// teamEventActor names who acted. Only the configuration acts without an
// actor; any other record without one lost it with the actor's principal.
func teamEventActor(ctx context.Context, event platformdomain.TeamEvent) string {
	switch {
	case event.Unattributed && (event.Action == "platform_member.configured" || event.Action == "platform_member.unconfigured"):
		return t(ctx, "platform.team.by_system")
	case event.Unattributed:
		return t(ctx, "platform.team.by", t(ctx, "platform.team.former_member"))
	}
	return t(ctx, "platform.team.by", displayOr(event.Actor, t(ctx, "platform.team.no_address")))
}

// assignable reports whether the viewer may touch a grant of role.
func assignable(roles []platformdomain.AssignableRole, role string) bool {
	_, ok := platformdomain.FindAssignable(roles, role)
	return ok
}

// defaultTeamRole is the role the add form selects: the one typed before a
// refusal, else the operator, the least of the built-in roles, else the
// first role the viewer may assign.
func defaultTeamRole(state teamPageState) string {
	for _, preferred := range []string{state.Form.Role, platformdomain.RoleOperator} {
		if assignable(state.Roles, preferred) {
			return preferred
		}
	}
	if len(state.Roles) > 0 {
		return state.Roles[0].Ref
	}
	return ""
}
