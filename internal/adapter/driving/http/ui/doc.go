// Package ui holds the console's application-owned templ components: the user
// and administrator shells, the home layout, the search dialog, and the
// compositions shadcn-templ does not provide (attention queue, status badge,
// figures, empty state, tiles and avatars).
//
// Components compose shadcn-templ primitives and never copy them. They take
// plain view values (Shell, PlatformShell, Signal, Command) filled in by the
// HTTP handlers, so this package depends on no core context and on nothing in
// the HTTP adapter. What the viewer may do arrives precomputed in Can; a
// component never decides authorization, it only omits what is not permitted.
//
// SourceLink renders the source offer that the HTTP adapter places in the
// render context with WithSourceURL, so no Shell field carries it.
//
// Copy comes from the internal/i18n catalogs through t(ctx, key), in the
// request language; the English source is in sentence case with ASCII
// punctuation. A state is shown as a translated word with its tint, never by
// color alone.
package ui
