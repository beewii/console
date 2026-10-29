package httpadapter

import (
	"context"
	"net/http"
	"strings"

	"golang.org/x/text/language"

	authdomain "github.com/beewii/console/internal/core/auth/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/beewii/console/internal/i18n"
)

// The language is resolved once per request: an explicit choice stored in a
// per-browser cookie, then Accept-Language, then the configured default. On a
// route that requires a session, the signed-in account's locale comes first.

const (
	localeCookieName = "console_locale"
	localeCookieAge  = 365 * 24 * 60 * 60
)

// localize stores the request language in its context and announces it, except
// on assets and health checks, which do not vary by language.
func localize(bundle *i18n.Bundle, fallback language.Tag, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag := language.Und
		if cookie, err := r.Cookie(localeCookieName); err == nil {
			tag, _ = bundle.Lookup(cookie.Value)
		}
		if tag == language.Und {
			tag = bundle.Match(r.Header.Get("Accept-Language"), fallback)
		}
		if !strings.HasPrefix(r.URL.Path, "/assets/") && !strings.HasPrefix(r.URL.Path, "/health/") {
			w.Header().Set("Content-Language", tag.String())
			w.Header().Add("Vary", "Accept-Language, Cookie")
		}
		next.ServeHTTP(w, r.WithContext(bundle.WithLanguage(r.Context(), tag)))
	})
}

// withAccountLanguage renders the request in the closest supported language
// to the account's locale, or in the default language without a close one: a
// stored tag the console does not offer, such as pt-BR, is kept on the
// account, and the cookie and Accept-Language apply only to an account without
// a choice.
func (h *handler) withAccountLanguage(w http.ResponseWriter, r *http.Request, identity authdomain.Identity) *http.Request {
	if identity.Locale == "" {
		return r
	}
	tag := h.locales.Closest(identity.Locale, h.defaultLocale)
	w.Header().Set("Content-Language", tag.String())
	return r.WithContext(h.locales.WithLanguage(r.Context(), tag))
}

// t translates a message key in the request language.
func t(ctx context.Context, key string, args ...any) string { return i18n.T(ctx, key, args...) }

// lang is the request language for the html lang attribute.
func lang(ctx context.Context) string { return i18n.Language(ctx).String() }

// setLocale stores the choice and returns to the page it was made on. Like the
// theme, it needs no session, so the sign-in page offers it too. A signed-in
// person's choice is also stored on their account, which every application
// then follows; it is a person's own choice, so it is never gated by the
// ownership of the member family.
func (h *handler) setLocale(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	tag, ok := h.locales.Lookup(r.PostFormValue("locale"))
	if !ok {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	if identity := h.signedInIdentity(r); identity != nil && identity.TenantID != "" && identity.ID != "" && h.tenancy != nil {
		requestID, _ := r.Context().Value(requestIDKey).(string)
		actor := tenantdomain.Actor{RequestID: requestID, TenantID: identity.TenantID, UserID: identity.ID}
		if err := h.tenancy.SetOwnLocale(r.Context(), actor, tag.String()); err != nil {
			h.logger.ErrorContext(r.Context(), "set account locale", "error", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: localeCookieName, Value: tag.String(), MaxAge: localeCookieAge, Path: "/", HttpOnly: true, Secure: h.secureCookies, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, returnPath(r, "/"), http.StatusSeeOther)
}
