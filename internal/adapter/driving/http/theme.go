package httpadapter

import (
	"context"
	"net/http"
)

// The theme preference is a per-browser cookie, not account data: it holds
// light or dark, and its absence means the operating system decides. The
// server renders it as data-theme on the html element, so the first paint
// already has the chosen colors.

const (
	themeCookieName = "console_theme"
	themeSystem     = "system"
	themeLight      = "light"
	themeDark       = "dark"
	themeCookieAge  = 365 * 24 * 60 * 60
)

const (
	themeKey       contextKey = "theme"
	requestPathKey contextKey = "request-path"
)

// withTheme puts the request's theme in its context for the layout, with the
// page the theme switch returns to.
func withTheme(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), themeKey, themeFromRequest(r))
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, requestPathKey, r.URL.RequestURI())))
	})
}

func requestPath(ctx context.Context) string {
	if path, ok := ctx.Value(requestPathKey).(string); ok {
		return path
	}
	return "/"
}

// themeFromRequest reads the cookie; any value other than light or dark is
// the system default.
func themeFromRequest(r *http.Request) string {
	cookie, err := r.Cookie(themeCookieName)
	if err == nil && (cookie.Value == themeLight || cookie.Value == themeDark) {
		return cookie.Value
	}
	return themeSystem
}

func themeFromContext(ctx context.Context) string {
	if theme, ok := ctx.Value(themeKey).(string); ok {
		return theme
	}
	return themeSystem
}

// dataTheme is the html attribute value; empty leaves the system in charge.
func dataTheme(ctx context.Context) string {
	if theme := themeFromContext(ctx); theme != themeSystem {
		return theme
	}
	return ""
}

// colorScheme tells the browser which built-in controls to draw.
func colorScheme(ctx context.Context) string {
	if theme := themeFromContext(ctx); theme != themeSystem {
		return theme
	}
	return "light dark"
}

// setTheme stores the choice and returns to the page it was made on. It needs
// no session, so the sign-in page offers it too.
func (h *handler) setTheme(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	cookie := &http.Cookie{Name: themeCookieName, Path: "/", HttpOnly: true, Secure: h.secureCookies, SameSite: http.SameSiteLaxMode}
	switch theme := r.PostFormValue("theme"); theme {
	case themeLight, themeDark:
		cookie.Value, cookie.MaxAge = theme, themeCookieAge
	case themeSystem:
		cookie.MaxAge = -1
	default:
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	http.SetCookie(w, cookie)
	http.Redirect(w, r, returnPath(r, "/"), http.StatusSeeOther)
}
