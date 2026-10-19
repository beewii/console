package domain

import (
	"errors"
	"fmt"
	"testing"
)

func TestCompatibleContract(t *testing.T) {
	for version, want := range map[string]bool{
		"0.1.0-draft.2": true,
		"0.1.7":         true,
		"0.2.0":         false,
		"1.1.0":         false,
		"0.1":           false,
		"0.1.x":         false,
		"":              false,
		"v0.1.0":        false,
	} {
		if got := CompatibleContract(version); got != want {
			t.Errorf("CompatibleContract(%q) = %v, want %v", version, got, want)
		}
	}
}

func TestCodeOf(t *testing.T) {
	wrapped := fmt.Errorf("read: %w", &RequestError{Code: "timeout"})
	if got := CodeOf(wrapped); got != "timeout" {
		t.Errorf("wrapped code = %q", got)
	}
	if got := CodeOf(errors.New("boom")); got != "request_failed" {
		t.Errorf("plain error code = %q", got)
	}
	if got := CodeOf(&RequestError{}); got != "request_failed" {
		t.Errorf("empty code = %q", got)
	}
}
