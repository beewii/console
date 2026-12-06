package domain

import (
	"errors"
	"testing"
)

func TestNormalizeMemberEmailAcceptsABareMailboxOnly(t *testing.T) {
	got, err := NormalizeMemberEmail("  Staff@Example.COM ")
	if err != nil || got != "staff@example.com" {
		t.Fatalf("got %q err=%v", got, err)
	}
	for _, value := range []string{"", "@", "x@", "@example.com", "a b@example.com", "<a@example.com>", "Ada <a@example.com>", `"a"@example.com`, "a@example.com (work)", "a@b@example.com"} {
		var validation *ValidationError
		if _, err := NormalizeMemberEmail(value); !errors.As(err, &validation) || validation.Field != "email" {
			t.Fatalf("%q: %v", value, err)
		}
	}
}
