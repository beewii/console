package assets

import "embed"

// Files contains the browser assets required by the production binary.
//
//go:embed css/output.css js vendor app fonts
var Files embed.FS
