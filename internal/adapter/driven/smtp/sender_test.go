package smtp

import (
	"context"
	"io"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"testing"

	"golang.org/x/text/language"

	"github.com/beewii/console/internal/core/accessmail/domain"
	"github.com/beewii/console/internal/i18n"
)

func TestSenderRejectsHeaderInjectionBeforeConnecting(t *testing.T) {
	locales, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	sender := New(Config{Address: "invalid:1", From: "no-reply@example.com", BaseURL: "https://app.example.com", Printer: locales.Printer(language.English)})
	err = sender.SendAccess(context.Background(), domain.Message{ID: "message", Recipient: "owner@example.com\r\nBcc:x@example.com", TenantName: "Tenant"})
	if err == nil || !strings.Contains(err.Error(), "invalid SMTP message fields") {
		t.Fatalf("error=%v", err)
	}
}

func TestAccessMessageIsLocalizedAndEncoded(t *testing.T) {
	locales, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	sender := New(Config{From: "no-reply@example.com", BaseURL: "https://app.example.com", Printer: locales.Printer(language.French)})
	raw, err := sender.accessMessage(domain.Message{ID: "message", Recipient: "owner@example.com", TenantName: "Démo"})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
	if err != nil || subject != "Accès à Démo" {
		t.Fatalf("subject=%q err=%v", subject, err)
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r > 127 }) {
		t.Fatal("message is not 7-bit")
	}
	body, err := io.ReadAll(quotedprintable.NewReader(parsed.Body))
	if err != nil {
		t.Fatal(err)
	}
	want := "Votre accès à Démo est prêt. Connectez-vous avec l'e-mail vérifié de votre fournisseur d'identité :\r\nhttps://app.example.com/sign-in\r\n"
	if string(body) != want {
		t.Fatalf("body=%q", body)
	}
}

func TestNewRequiresAPrinter(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("New accepted a nil Printer")
		}
	}()
	New(Config{Address: "invalid:1", From: "no-reply@example.com", BaseURL: "https://app.example.com"})
}

func decodedBody(t *testing.T, raw string) (subject, body string) {
	t.Helper()
	parsed, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	subject, err = new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := io.ReadAll(quotedprintable.NewReader(parsed.Body))
	if err != nil {
		t.Fatal(err)
	}
	return subject, string(decoded)
}

// A notice says that the operator acted, and nothing about what they did.
func TestNoticeCarriesNoDetail(t *testing.T) {
	locales, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	sender := New(Config{From: "no-reply@example.com", BaseURL: "https://app.example.com", Printer: locales.Printer(language.English)})
	raw, err := sender.accessMessage(domain.Message{ID: "message", Type: domain.NoticeType, Recipient: "owner@example.com", TenantName: "Demo"})
	if err != nil {
		t.Fatal(err)
	}
	subject, body := decodedBody(t, raw)
	if subject != "Activity on Demo" {
		t.Fatalf("subject=%q", subject)
	}
	if want := "The platform operator changed something about Demo. Sign in and read its activity:\r\nhttps://app.example.com/sign-in\r\n"; body != want {
		t.Fatalf("body=%q", body)
	}
}

func TestPrivacyNoticeReachesEveryMessage(t *testing.T) {
	locales, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	const notice = "https://example.com/privacy"
	sender := New(Config{From: "no-reply@example.com", BaseURL: "https://app.example.com", PrivacyNoticeURL: notice, Printer: locales.Printer(language.English)})
	for _, messageType := range []string{domain.MessageType, domain.NoticeType} {
		raw, err := sender.accessMessage(domain.Message{ID: "message", Type: messageType, Recipient: "owner@example.com", TenantName: "Demo"})
		if err != nil {
			t.Fatal(err)
		}
		if _, body := decodedBody(t, raw); !strings.Contains(body, "Privacy notice: "+notice) {
			t.Fatalf("type=%s body=%q", messageType, body)
		}
	}
}
