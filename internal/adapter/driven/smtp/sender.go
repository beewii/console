package smtp

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	netsmtp "net/smtp"
	"net/url"
	"strings"
	"time"

	"github.com/kvitrvn/go-saas/internal/core/accessmail/domain"
	"github.com/kvitrvn/go-saas/internal/core/accessmail/port/driven"
)

type Config struct {
	Address, From, Username, Password, BaseURL string
	StartTLS                                   bool
	Timeout                                    time.Duration
}
type Sender struct{ config Config }

var _ driven.Sender = (*Sender)(nil)

func New(config Config) *Sender {
	if config.Timeout <= 0 {
		config.Timeout = 15 * time.Second
	}
	return &Sender{config: config}
}

func (s *Sender) SendAccess(ctx context.Context, message domain.Message) error {
	if strings.ContainsAny(s.config.From, "\r\n") || strings.ContainsAny(message.Recipient, "\r\n") || strings.ContainsAny(message.TenantName, "\r\n") {
		return errors.New("invalid SMTP message fields")
	}
	dialer := net.Dialer{Timeout: s.config.Timeout}
	conn, err := dialer.DialContext(ctx, "tcp", s.config.Address)
	if err != nil {
		return fmt.Errorf("connect SMTP: %w", err)
	}
	defer conn.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	_ = conn.SetDeadline(time.Now().Add(s.config.Timeout))
	host, _, err := net.SplitHostPort(s.config.Address)
	if err != nil {
		return fmt.Errorf("parse SMTP address: %w", err)
	}
	client, err := netsmtp.NewClient(conn, host)
	if err != nil {
		return fmt.Errorf("open SMTP client: %w", err)
	}
	defer client.Close()
	if s.config.StartTLS {
		if err := client.StartTLS(&tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}); err != nil {
			return fmt.Errorf("start SMTP TLS: %w", err)
		}
	}
	if s.config.Username != "" {
		if err := client.Auth(netsmtp.PlainAuth("", s.config.Username, s.config.Password, host)); err != nil {
			return fmt.Errorf("authenticate SMTP: %w", err)
		}
	}
	if err := client.Mail(s.config.From); err != nil {
		return fmt.Errorf("set SMTP sender: %w", err)
	}
	if err := client.Rcpt(message.Recipient); err != nil {
		return fmt.Errorf("set SMTP recipient: %w", err)
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("open SMTP body: %w", err)
	}
	base, _ := url.Parse(s.config.BaseURL)
	link := strings.TrimSuffix(s.config.BaseURL, "/") + "/sign-in"
	messageIDHost := base.Hostname()
	if messageIDHost == "" {
		messageIDHost = "localhost"
	}
	body := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: Access to %s\r\nMessage-ID: <%s@%s>\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\nAccess to %s is ready. Sign in with your verified provider email:\r\n%s\r\n", s.config.From, message.Recipient, message.TenantName, message.ID, messageIDHost, message.TenantName, link)
	bw := bufio.NewWriter(w)
	if _, err := bw.WriteString(body); err != nil {
		_ = w.Close()
		return fmt.Errorf("write SMTP body: %w", err)
	}
	if err := bw.Flush(); err != nil {
		_ = w.Close()
		return fmt.Errorf("flush SMTP body: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("close SMTP body: %w", err)
	}
	if err := client.Quit(); err != nil {
		return fmt.Errorf("quit SMTP: %w", err)
	}
	return nil
}
