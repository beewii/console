package i18n

import (
	"context"

	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

type contextKey struct{}

// localization is the request language with its printer and the bundle it
// was resolved from.
type localization struct {
	bundle  *Bundle
	tag     language.Tag
	printer *message.Printer
}

// Option is one supported language for a language selector.
type Option struct {
	Tag, Name string
	Current   bool
}

// WithLanguage returns a context that renders messages in tag.
func (b *Bundle) WithLanguage(ctx context.Context, tag language.Tag) context.Context {
	return context.WithValue(ctx, contextKey{}, localization{bundle: b, tag: tag, printer: b.Printer(tag)})
}

func from(ctx context.Context) localization {
	l, _ := ctx.Value(contextKey{}).(localization)
	return l
}

// T formats the message key in the context language. Without one, it returns
// the key, so a missing middleware shows up as keys instead of failing.
func T(ctx context.Context, key string, args ...any) string {
	l := from(ctx)
	if l.printer == nil {
		return key
	}
	return l.printer.Sprintf(key, args...)
}

// Language returns the context language, or the source language without one.
func Language(ctx context.Context) language.Tag {
	if l := from(ctx); l.printer != nil {
		return l.tag
	}
	return Source
}

// Options lists the supported languages by native name, the context language
// marked current.
func Options(ctx context.Context) []Option {
	l := from(ctx)
	if l.bundle == nil {
		return nil
	}
	options := make([]Option, 0, len(l.bundle.tags))
	for _, tag := range l.bundle.tags {
		options = append(options, Option{Tag: tag.String(), Name: l.bundle.Name(tag), Current: tag == l.tag})
	}
	return options
}
