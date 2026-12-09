package auth

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"strings"

	"github.com/go-hypercube/go-hypercube/i18n"
)

// deliveryContext restores the captured language when a sender is used directly.
func deliveryContext(ctx context.Context, message Message) (context.Context, error) {
	if message.Locale == "" {
		return ctx, nil
	}
	translator, err := i18n.FromContext(ctx)
	if err != nil {
		return nil, err
	}
	return i18n.WithLocale(ctx, translator.Match(message.Locale, "")), nil
}

// deliveryBody translates a complete message without interpolating an English purpose.
func deliveryBody(ctx context.Context, message Message, channel string) (string, error) {
	purpose := "code"
	switch message.Purpose {
	case "registration":
		purpose = "registration"
	case "password reset":
		purpose = "password_reset"
	case "identifier verification":
		purpose = "identifier_verification"
	}
	return i18n.Translate(ctx, i18n.Message{ID: "auth.delivery." + channel + "." + purpose, Data: map[string]any{"Code": message.Code}})
}

// message builds the SMTP wire message, checking raw headers before MIME encoding.
func (s *SMTP) message(ctx context.Context, message Message) (string, error) {
	ctx, err := deliveryContext(ctx, message)
	if err != nil {
		return "", err
	}
	var subject, body string
	if s.Template != nil {
		subject, body = s.Template(message)
	} else {
		subject, err = i18n.Translate(ctx, i18n.Message{ID: "auth.delivery.subject"})
		if err != nil {
			return "", err
		}
		body, err = deliveryBody(ctx, message, "email")
		if err != nil {
			return "", err
		}
	}
	if strings.ContainsAny(subject+s.From+message.To, "\r\n") {
		return "", ErrInvalidInput
	}
	var encoded bytes.Buffer
	encoder := quotedprintable.NewWriter(&encoded)
	if _, err := io.WriteString(encoder, body); err != nil {
		return "", fmt.Errorf("encode email body: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return "", fmt.Errorf("finish email body: %w", err)
	}
	return fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n%s\r\n", s.From, message.To, mime.QEncoding.Encode("UTF-8", subject), encoded.String()), nil
}

// message formats a custom or catalog-backed SMS body using the captured locale.
func (t *Twilio) message(ctx context.Context, message Message) (string, error) {
	if t.Template != nil {
		return t.Template(message), nil
	}
	ctx, err := deliveryContext(ctx, message)
	if err != nil {
		return "", err
	}
	return deliveryBody(ctx, message, "sms")
}
