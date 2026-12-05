package auth

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"strings"
	"time"
)

// Delivery routes authentication messages to channel-specific senders.
type Delivery struct {
	// Email and Phone deliver messages for their respective identifier kinds.
	Email, Phone Sender
}

// ValidateChannels checks that enabled channels have a sender.
func (d Delivery) ValidateChannels(email, phone bool) error {
	if email && nilValue(d.Email) || phone && nilValue(d.Phone) {
		return fmt.Errorf("%w: sender missing for enabled channel", ErrInvalidInput)
	}
	return d.Validate()
}

// Validate validates each configured sender.
func (d Delivery) Validate() error {
	for _, sender := range []Sender{d.Email, d.Phone} {
		if validator, ok := sender.(interface{ Validate() error }); ok {
			if e := validator.Validate(); e != nil {
				return e
			}
		}
	}
	return nil
}

// Send delivers an authentication message using the supplied context.
func (d Delivery) Send(ctx context.Context, m Message) error {
	var sender Sender
	switch m.Kind {
	case Email:
		sender = d.Email
	case Phone:
		sender = d.Phone
	default:
		return ErrInvalidInput
	}
	if sender == nil {
		return ErrDisabled
	}
	return sender.Send(ctx, m)
}

// SMTP requires verified TLS, either implicit TLS or STARTTLS. Plaintext
// delivery is deliberately not a production default.
type SMTP struct {
	// Address is the server address; Username and Password authenticate; From identifies the sender.
	Address, Username, Password, From string
	// ImplicitTLS starts TLS immediately instead of upgrading with STARTTLS.
	ImplicitTLS bool
	// Template optionally formats the subject and body for a message.
	Template func(Message) (subject, body string)
}

// Validate checks SMTP addressing and sender configuration.
func (s *SMTP) Validate() error {
	if s == nil {
		return fmt.Errorf("%w: SMTP sender required", ErrInvalidInput)
	}
	host, port, e := net.SplitHostPort(s.Address)
	if e != nil || host == "" || port == "" {
		return fmt.Errorf("%w: SMTP host:port required", ErrInvalidInput)
	}
	if _, e = mail.ParseAddress(s.From); e != nil || strings.ContainsAny(s.From, "\r\n") {
		return fmt.Errorf("%w: mail sender address required", ErrInvalidInput)
	}
	return nil
}

// Send delivers an authentication message using the supplied context.
func (s *SMTP) Send(ctx context.Context, m Message) error {
	host, _, e := net.SplitHostPort(s.Address)
	if e != nil {
		return e
	}
	from, e := mail.ParseAddress(s.From)
	if e != nil {
		return e
	}
	to, e := mail.ParseAddress(m.To)
	if e != nil {
		return e
	}
	cfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	var conn net.Conn
	if s.ImplicitTLS {
		conn, e = (&tls.Dialer{Config: cfg}).DialContext(ctx, "tcp", s.Address)
	} else {
		conn, e = (&net.Dialer{}).DialContext(ctx, "tcp", s.Address)
	}
	if e != nil {
		return fmt.Errorf("smtp connect: %w", e)
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	deadline := time.Now().Add(10 * time.Second)
	if d, ok := ctx.Deadline(); ok {
		deadline = d
	}
	if e = conn.SetDeadline(deadline); e != nil {
		return e
	}
	client, e := smtp.NewClient(conn, host)
	if e != nil {
		return e
	}
	defer func() { _ = client.Close() }()
	if !s.ImplicitTLS {
		if e = client.StartTLS(cfg); e != nil {
			return fmt.Errorf("smtp TLS: %w", e)
		}
	}
	if s.Username != "" {
		if e = client.Auth(smtp.PlainAuth("", s.Username, s.Password, host)); e != nil {
			return e
		}
	}
	subject, body := "Your authentication code", "Your "+m.Purpose+" code is: "+m.Code+"\r\nIf you did not request this code, ignore this message."
	if s.Template != nil {
		subject, body = s.Template(m)
	}
	if strings.ContainsAny(subject+s.From+m.To, "\r\n") {
		return ErrInvalidInput
	}
	if e = client.Mail(from.Address); e != nil {
		return e
	}
	if e = client.Rcpt(to.Address); e != nil {
		return e
	}
	w, e := client.Data()
	if e != nil {
		return e
	}
	_, e = fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n", s.From, m.To, subject, body)
	if e != nil {
		_ = w.Close()
		return e
	}
	if e = w.Close(); e != nil {
		return e
	}
	return client.Quit()
}

// Twilio delivers verification codes through the Twilio Messages API.
type Twilio struct {
	// AccountSID and AuthToken authenticate the account; From identifies the sending number.
	AccountSID, AuthToken, From string
	// Client optionally supplies the HTTP transport.
	Client *http.Client
	// Template optionally formats the SMS body.
	Template func(Message) string
}

// Validate checks Twilio credentials and sender configuration.
func (t *Twilio) Validate() error {
	if t == nil || t.AccountSID == "" || t.AuthToken == "" || t.From == "" || strings.ContainsAny(t.AccountSID, "/ ?#") {
		return fmt.Errorf("%w: Twilio credentials and sender required", ErrInvalidInput)
	}
	return nil
}

// Send delivers an authentication message using the supplied context.
func (t *Twilio) Send(ctx context.Context, m Message) error {
	if t.AccountSID == "" || t.AuthToken == "" || t.From == "" || strings.ContainsAny(t.AccountSID, "/ ?#") {
		return ErrInvalidInput
	}
	body := "Your " + m.Purpose + " code is " + m.Code
	if t.Template != nil {
		body = t.Template(m)
	}
	values := url.Values{"To": {m.To}, "From": {t.From}, "Body": {body}}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.twilio.com/2010-04-01/Accounts/"+url.PathEscape(t.AccountSID)+"/Messages.json", strings.NewReader(values.Encode()))
	if e != nil {
		return e
	}
	req.SetBasicAuth(t.AccountSID, t.AuthToken)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := t.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	response, e := client.Do(req)
	if e != nil {
		return fmt.Errorf("sms delivery: %w", e)
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("sms delivery: status %d", response.StatusCode)
	}
	return nil
}
