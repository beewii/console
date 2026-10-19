package smtp

import (
	"context"
	"strings"
	"testing"

	"github.com/kvitrvn/go-saas/internal/core/accessmail/domain"
)

func TestSenderRejectsHeaderInjectionBeforeConnecting(t *testing.T) {
	sender := New(Config{Address: "invalid:1", From: "no-reply@example.com", BaseURL: "https://app.example.com"})
	err := sender.SendAccess(context.Background(), domain.Message{ID: "message", Recipient: "owner@example.com\r\nBcc:x@example.com", TenantName: "Tenant"})
	if err == nil || !strings.Contains(err.Error(), "invalid SMTP message fields") {
		t.Fatalf("error=%v", err)
	}
}
