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
// Copy is English, in sentence case, with ASCII punctuation. A state is shown
// as a word with its tint, never by color alone.
package ui
