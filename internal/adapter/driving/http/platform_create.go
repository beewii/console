package httpadapter

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// Creation goes through server-rendered steps. Nothing is stored before the last one:
// values travel between steps as hidden fields in POST bodies, never in a URL, and the
// final POST /platform/tenants creates everything in one transaction.
const (
	createStepIdentity = iota + 1
	createStepOwner
	createStepDomain
	createStepReview
)

// createContactRows is how many contacts creation offers. Others are added afterwards
// from the tenant's Contacts tab.
const createContactRows = 3

type createTenantState struct {
	// Input.Contacts always holds createContactRows rows, blank ones included.
	Input          platformdomain.CreateTenant
	Step           int
	SharedHostname string
	Error          string
	Field          string
}

func createFormFromRequest(r *http.Request) platformdomain.CreateTenant {
	input := platformdomain.CreateTenant{
		Slug: r.PostFormValue("slug"), Name: r.PostFormValue("name"), Domain: r.PostFormValue("domain"),
		OwnerEmail: r.PostFormValue("owner_email"), OwnerName: r.PostFormValue("owner_name"),
		Record: platformdomain.Record{LegalName: r.PostFormValue("legal_name"), Country: r.PostFormValue("country"), RegistrationNumber: r.PostFormValue("registration_number"), ExternalReference: r.PostFormValue("external_reference")},
	}
	for row := range createContactRows {
		input.Contacts = append(input.Contacts, platformdomain.NewContact{
			Email:       r.PostFormValue(contactField(row, "email")),
			DisplayName: r.PostFormValue(contactField(row, "name")),
			Functions:   r.PostForm[contactField(row, "function")],
		})
	}
	return input
}

func contactField(row int, name string) string {
	return "contact_" + strconv.Itoa(row) + "_" + name
}

// withoutBlankContacts drops the rows nobody filled in. A row with anything in it stays,
// so a missing address is refused rather than silently lost.
func withoutBlankContacts(input platformdomain.CreateTenant) platformdomain.CreateTenant {
	var typed []platformdomain.NewContact
	for _, contact := range input.Contacts {
		if strings.TrimSpace(contact.Email) != "" || strings.TrimSpace(contact.DisplayName) != "" || len(contact.Functions) > 0 {
			typed = append(typed, contact)
		}
	}
	input.Contacts = typed
	return input
}

// suggestSlug derives an address from a name: "Société Générale" gives
// "societe-generale". It reserves nothing, and is empty when the name has no letter or
// digit it can keep.
func suggestSlug(name string) string {
	plain, _, err := transform.String(transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC), name)
	if err != nil {
		plain = name
	}
	var slug strings.Builder
	separated := true
	for _, r := range strings.ToLower(plain) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			slug.WriteRune(r)
			separated = false
		case !separated:
			slug.WriteByte('-')
			separated = true
		}
	}
	return strings.Trim(slug.String()[:min(slug.Len(), 63)], "-")
}

// createStepOfField names the step holding a refused field.
func createStepOfField(field string) int {
	switch field {
	case "slug", "name", "legal_name", "country", "registration_number", "external_reference":
		return createStepIdentity
	case "domain":
		return createStepDomain
	}
	return createStepOwner
}

func (h *handler) renderCreateTenant(w http.ResponseWriter, r *http.Request, status int, state createTenantState) {
	state.SharedHostname = h.baseHostname
	h.renderPlatform(w, r, status, h.createTenantShell(r), createTenantMain(state))
}

func (h *handler) platformNewTenant(w http.ResponseWriter, r *http.Request) {
	h.renderCreateTenant(w, r, http.StatusOK, createTenantState{Step: createStepIdentity, Input: platformdomain.CreateTenant{Contacts: make([]platformdomain.NewContact, createContactRows)}})
}

// platformCreateStep answers Next and Back. Next validates what the last step will
// check, and Back keeps what was typed without validating anything.
func (h *handler) platformCreateStep(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.platformFailure(w, r, "parse platform tenant form", &platformdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	step := min(max(atoiOr(r.PostFormValue("step"), createStepIdentity), createStepIdentity), createStepReview)
	state := createTenantState{Input: createFormFromRequest(r), Step: step}
	if r.PostFormValue("action") == "back" {
		state.Step = max(step-1, createStepIdentity)
		h.renderCreateTenant(w, r, http.StatusOK, state)
		return
	}
	if status, err := h.validateCreateStep(r, &state); err != nil {
		h.platformFailure(w, r, "check tenant address", err)
		return
	} else if status != http.StatusOK {
		h.renderCreateTenant(w, r, status, state)
		return
	}
	state.Step = min(step+1, createStepReview)
	h.renderCreateTenant(w, r, http.StatusOK, state)
}

// validateCreateStep fills the state's error and returns the status to show it with. An
// error it returns is one the page cannot explain.
func (h *handler) validateCreateStep(r *http.Request, state *createTenantState) (int, error) {
	ctx := r.Context()
	refuse := func(err error) (int, error) {
		var validation *platformdomain.ValidationError
		if !errors.As(err, &validation) {
			return 0, err
		}
		state.Error, state.Field = createFieldMessage(ctx, validation), validation.Field
		return http.StatusBadRequest, nil
	}
	switch state.Step {
	case createStepIdentity:
		if _, err := platformdomain.NormalizeName(state.Input.Name); err != nil {
			return refuse(err)
		}
		if strings.TrimSpace(state.Input.Slug) == "" {
			state.Input.Slug = suggestSlug(state.Input.Name)
		}
		input, err := platformdomain.NormalizeCreateIdentity(state.Input)
		if err != nil {
			return refuse(err)
		}
		available, err := h.platform.AddressAvailable(ctx, h.platformActor(r), input.Slug)
		if err != nil {
			return refuse(err)
		}
		if !available {
			state.Error, state.Field = t(ctx, "platform.new_tenant.address_taken"), "slug"
			return http.StatusConflict, nil
		}
	case createStepOwner:
		if _, err := platformdomain.NormalizeCreateOwner(withoutBlankContacts(state.Input)); err != nil {
			return refuse(err)
		}
	case createStepDomain:
		if _, err := platformdomain.NormalizeCreateDomain(state.Input); err != nil {
			return refuse(err)
		}
	}
	return http.StatusOK, nil
}

// platformCreateTenant is the final, atomic step. A refusal returns to the step holding
// what was refused, with everything typed still in place.
func (h *handler) platformCreateTenant(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.platformFailure(w, r, "parse platform tenant form", &platformdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	ctx := r.Context()
	form := createFormFromRequest(r)
	tenant, err := h.platform.CreateTenant(ctx, h.platformActor(r), withoutBlankContacts(form))
	state := createTenantState{Input: form}
	var validation *platformdomain.ValidationError
	status := http.StatusConflict
	switch {
	case err == nil:
		http.Redirect(w, r, "/platform/tenants/"+tenant.ID+"?created=1&tab=provisioning", http.StatusSeeOther)
		return
	case errors.As(err, &validation):
		state.Step, state.Error, state.Field, status = createStepOfField(validation.Field), createFieldMessage(ctx, validation), validation.Field, http.StatusBadRequest
	case errors.Is(err, platformdomain.ErrConflict):
		state.Step, state.Error, state.Field = createStepIdentity, t(ctx, "platform.new_tenant.address_taken"), "slug"
	case errors.Is(err, platformdomain.ErrOwnAddress):
		state.Step, state.Error = createStepOwner, t(ctx, "platform.contacts.own_address")
	default:
		h.platformFailure(w, r, "create platform tenant", err)
		return
	}
	h.renderCreateTenant(w, r, status, state)
}

func createFieldMessage(ctx context.Context, err *platformdomain.ValidationError) string {
	switch err.Field {
	case "slug":
		return t(ctx, "platform.new_tenant.slug_invalid")
	case "name":
		return t(ctx, "platform.new_tenant.name_invalid")
	case "owner_email":
		return t(ctx, "platform.new_tenant.owner_email_invalid")
	case "owner_name":
		return t(ctx, "contact.name_invalid")
	case "domain":
		return t(ctx, "platform.new_tenant.domain_invalid")
	case "contacts":
		return t(ctx, "platform.new_tenant.contact_duplicate")
	}
	if message := recordFieldMessage(ctx, err.Field); message != "" {
		return message
	}
	if message := contactFieldMessage(ctx, err.Field); message != "" {
		return message
	}
	return t(ctx, "platform.new_tenant.check_values")
}

// createContactLabel names one contact row.
func createContactLabel(ctx context.Context, row int) string {
	return t(ctx, "platform.new_tenant.contact_row", row+1)
}
