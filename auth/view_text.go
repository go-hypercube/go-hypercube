package auth

import (
	"github.com/go-hypercube/go-hypercube/i18n"
	"github.com/go-hypercube/go-hypercube/web"
)

// viewBuilder assembles translations and prevents rendering after a translation failure.
type viewBuilder struct {
	// c supplies the locale and shared application translator.
	c *web.Context
	// err retains the first translation failure while the screen is assembled.
	err error
}

// text renders a catalog key with optional named placeholder data.
func (b *viewBuilder) text(id string, data ...map[string]any) string {
	if b.err != nil {
		return ""
	}
	message := i18n.Message{ID: id}
	if len(data) > 0 {
		message.Data = data[0]
	}
	var text string
	text, b.err = b.c.T(message)
	return text
}

// render supplies language metadata and translated accessibility text before rendering.
func (b *viewBuilder) render(service *Service, status int, data ViewData) error {
	data.Locale = b.c.Locale().String()
	data.Direction = i18n.Direction(b.c.Locale())
	if data.QR != "" {
		data.QRAlt = b.text("auth.ui.qr_alt")
	}
	if data.Secret != "" {
		data.ManualSetupLabel = b.text("auth.ui.manual_setup")
	}
	if b.err != nil {
		return b.err
	}
	return service.renderStatus(b.c, status, data)
}
