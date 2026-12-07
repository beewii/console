package httpadapter

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// contactForm holds what was typed in an add form after a refusal. Kind says which
// of the two forms it belongs to.
type contactForm struct {
	Kind, Email, DisplayName string
	Functions                []string
}

// platformTenantContacts is the one page that names people. Opening it writes the
// audit record, with the read, in the store.
func (h *handler) platformTenantContacts(w http.ResponseWriter, r *http.Request) {
	state, err := h.tenantPage(r, "contacts")
	if err != nil {
		h.platformFailure(w, r, "read tenant contacts", err)
		return
	}
	h.renderTenantPage(w, r, http.StatusOK, state)
}

// contactFieldMessage explains a refused contact field, in either shell. A field
// that is not part of a contact has no message here.
func contactFieldMessage(ctx context.Context, field string) string {
	switch field {
	case "email":
		return t(ctx, "contact.email_invalid")
	case "display_name":
		return t(ctx, "contact.name_invalid")
	case "functions":
		return t(ctx, "contact.functions_invalid")
	}
	return ""
}

// platformContactRefusal names an answer the contacts page can explain. Every other
// error, and an unknown account or tenant, goes to platformFailure.
func platformContactRefusal(ctx context.Context, err error) (int, string) {
	var validation *platformdomain.ValidationError
	switch {
	case errors.As(err, &validation):
		return http.StatusBadRequest, contactFieldMessage(ctx, validation.Field)
	case errors.Is(err, platformdomain.ErrConflict):
		return http.StatusConflict, t(ctx, "contact.address_taken")
	case errors.Is(err, platformdomain.ErrOwnAddress):
		return http.StatusConflict, t(ctx, "platform.contacts.own_address")
	case errors.Is(err, platformdomain.ErrLastOwner):
		return http.StatusConflict, t(ctx, "platform.contacts.last_owner")
	case errors.Is(err, platformdomain.ErrMemberLimit):
		return http.StatusConflict, t(ctx, "notice.member_limit.message")
	case errors.Is(err, platformdomain.ErrRefused):
		return http.StatusConflict, t(ctx, "platform.contacts.refused")
	}
	return 0, ""
}

// finishContactAct answers one act on a contact: back to the page with a notice, or
// the page again with the refusal and what was typed.
func (h *handler) finishContactAct(w http.ResponseWriter, r *http.Request, err error, notice string, form contactForm) {
	if err == nil {
		http.Redirect(w, r, "/platform/tenants/"+url.PathEscape(r.PathValue("tenantID"))+"/contacts?notice="+url.QueryEscape(notice), http.StatusSeeOther)
		return
	}
	status, message := platformContactRefusal(r.Context(), err)
	if message == "" {
		h.platformFailure(w, r, "change tenant contact", err)
		return
	}
	state, readErr := h.tenantPage(r, "contacts")
	if readErr != nil {
		h.platformFailure(w, r, "read tenant contacts", readErr)
		return
	}
	state.ContactError, state.ContactForm = message, form
	h.renderTenantPage(w, r, status, state)
}

func (h *handler) parseContactForm(w http.ResponseWriter, r *http.Request) bool {
	if err := r.ParseForm(); err != nil {
		h.platformFailure(w, r, "parse tenant contact form", &platformdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return false
	}
	return true
}

func (h *handler) platformAddContact(w http.ResponseWriter, r *http.Request) {
	if !h.parseContactForm(w, r) {
		return
	}
	form := contactForm{Kind: "contact", Email: r.PostFormValue("email"), DisplayName: r.PostFormValue("display_name"), Functions: r.PostForm["function"]}
	err := h.platform.AddContact(r.Context(), h.platformActor(r), r.PathValue("tenantID"), platformdomain.NewContact{Email: form.Email, DisplayName: form.DisplayName, Functions: form.Functions})
	h.finishContactAct(w, r, err, "contact-added", form)
}

func (h *handler) platformAddOwner(w http.ResponseWriter, r *http.Request) {
	if !h.parseContactForm(w, r) {
		return
	}
	form := contactForm{Kind: "owner", Email: r.PostFormValue("email"), DisplayName: r.PostFormValue("display_name")}
	err := h.platform.AddOwner(r.Context(), h.platformActor(r), r.PathValue("tenantID"), platformdomain.NewContact{Email: form.Email, DisplayName: form.DisplayName})
	h.finishContactAct(w, r, err, "owner-added", form)
}

func (h *handler) platformSetContactFunctions(w http.ResponseWriter, r *http.Request) {
	if !h.parseContactForm(w, r) {
		return
	}
	err := h.platform.SetContactFunctions(r.Context(), h.platformActor(r), r.PathValue("tenantID"), r.PathValue("userID"), r.PostForm["function"])
	h.finishContactAct(w, r, err, "contact-updated", contactForm{})
}

func (h *handler) platformCorrectContact(w http.ResponseWriter, r *http.Request) {
	if !h.parseContactForm(w, r) {
		return
	}
	err := h.platform.CorrectContact(r.Context(), h.platformActor(r), r.PathValue("tenantID"), r.PathValue("userID"), r.PostFormValue("email"), r.PostFormValue("display_name"))
	h.finishContactAct(w, r, err, "contact-corrected", contactForm{})
}

func (h *handler) platformSetContactStatus(w http.ResponseWriter, r *http.Request) {
	if !h.parseContactForm(w, r) {
		return
	}
	err := h.platform.SetContactStatus(r.Context(), h.platformActor(r), r.PathValue("tenantID"), r.PathValue("userID"), platformdomain.Status(r.PostFormValue("status")))
	h.finishContactAct(w, r, err, "contact-status", contactForm{})
}

func (h *handler) platformRequeueContactEmail(w http.ResponseWriter, r *http.Request) {
	err := h.platform.RequeueContactEmail(r.Context(), h.platformActor(r), r.PathValue("tenantID"), r.PathValue("userID"))
	h.finishContactAct(w, r, err, "contact-email", contactForm{})
}
