package ui

import "context"

type sourceURLKey struct{}

// WithSourceURL places the source offer in the context every template renders
// with; SourceLink reads it there, so no page or shell carries it as state.
func WithSourceURL(ctx context.Context, url string) context.Context {
	return context.WithValue(ctx, sourceURLKey{}, url)
}

func sourceURL(ctx context.Context) string {
	url, _ := ctx.Value(sourceURLKey{}).(string)
	return url
}
