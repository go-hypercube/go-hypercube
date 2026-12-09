package auth

import (
	"bytes"
	"encoding/base64"
	"html/template"
	"image/png"

	"github.com/go-hypercube/go-hypercube/web"
	"github.com/pquerna/otp"
)

// ViewRenderer renders authentication screens using application templates.
type ViewRenderer interface {
	// Render writes the supplied screen with its HTTP status.
	Render(*web.Context, int, ViewData) error
}

// ViewRendererFunc adapts a function to ViewRenderer.
type ViewRendererFunc func(*web.Context, int, ViewData) error

// Render calls the wrapped screen renderer.
func (f ViewRendererFunc) Render(c *web.Context, status int, v ViewData) error {
	return f(c, status, v)
}

// ViewField describes one authentication form input.
type ViewField struct {
	// Name is the submitted key; Label is visible text; Type selects the input; Value supplies its initial value.
	Name, Label, Type, Value string
	// Choices lists allowed choices for a select field.
	Choices []ViewChoice
}

// ViewChoice separates stable form values from translated labels.
type ViewChoice struct {
	// Value is the submitted machine-readable value.
	Value string
	// Label is the translated visible text.
	Label string
}

// ViewForm describes a POST form on an authentication screen.
type ViewForm struct {
	// Action is the target URL; Button is the submit label.
	Action, Button string
	// Fields contains the form's inputs.
	Fields []ViewField
}
type (
	// ViewLink describes a navigation link on an authentication screen.
	ViewLink struct {
		// Label is the visible text; URL is the destination.
		Label, URL string
	}
	// ViewData describes a complete authentication screen for built-in or custom renderers.
	ViewData struct {
		// Locale is the selected language; Direction is ltr or rtl.
		Locale, Direction string
		// QRAlt and ManualSetupLabel describe enrollment material accessibly.
		QRAlt, ManualSetupLabel string
		// Title names the screen; Notice explains its state; Secret holds enrollment material when needed.
		Title, Notice, Secret string
		// QR contains the generated enrollment QR image URL.
		QR template.URL
		// Forms contains the screen's POST forms.
		Forms []ViewForm
		// Links contains navigation destinations.
		Links []ViewLink
		// Codes contains recovery codes shown once after issuance.
		Codes []string
		// CSRF supplies the current browser CSRF token.
		CSRF string
	}
)

// defaultView is the escaped built-in authentication screen template.
var defaultView = template.Must(template.New("auth").Parse(`<!doctype html>
<html lang="{{.Locale}}" dir="{{.Direction}}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>{{.Title}}</title>
<style>body{font:17px/1.6 system-ui,sans-serif;color:#243029;background:#f5f6f2;max-width:42rem;margin:3rem auto;padding:0 1.25rem}h1{line-height:1.2}form{background:white;border:1px solid #d3dbd0;padding:1.5rem;margin:1rem 0}label{display:block;margin:.7rem 0}input:not([type=checkbox]),select{box-sizing:border-box;display:block;width:100%;font:inherit;padding:.6rem;border:1px solid #849381}button{font:inherit;padding:.55rem 1rem;cursor:pointer;background:#294832;color:white;border:0;margin-top:1rem}a{color:#294832}nav{display:flex;gap:1.2rem;flex-wrap:wrap}code{overflow-wrap:anywhere}img{max-width:100%}</style></head>
<body><main><h1>{{.Title}}</h1>{{if .Notice}}<p role="status">{{.Notice}}</p>{{end}}
{{if .QR}}<img src="{{.QR}}" alt="{{.QRAlt}}">{{end}}
{{if .Secret}}<p>{{.ManualSetupLabel}} <code dir="ltr">{{.Secret}}</code></p>{{end}}
{{if .Codes}}<ul>{{range .Codes}}<li><code dir="ltr">{{.}}</code></li>{{end}}</ul>{{end}}
{{$csrf:=.CSRF}}{{range .Forms}}<form method="post" action="{{.Action}}"><input type="hidden" name="_token" value="{{$csrf}}">
{{range .Fields}}{{if eq .Type "hidden"}}<input type="hidden" name="{{.Name}}" value="{{.Value}}">{{else}}<label>{{.Label}}
{{if .Choices}}<select name="{{.Name}}">{{range .Choices}}<option value="{{.Value}}">{{.Label}}</option>{{end}}</select>
{{else}}<input name="{{.Name}}" type="{{.Type}}" value="{{.Value}}" {{if eq .Type "password"}}autocomplete="current-password"{{end}}>{{end}}</label>{{end}}{{end}}
<button type="submit">{{.Button}}</button></form>{{end}}
<nav>{{range .Links}}<a href="{{.URL}}">{{.Label}}</a>{{end}}</nav></main></body></html>`))

// renderStatus renders a screen through the configured renderer or built-in template.
func (s *Service) renderStatus(c *web.Context, status int, v ViewData) error {
	c.Response.Header().Set("Cache-Control", "no-store")
	// Keep same-origin form POSTs from acquiring an opaque Origin that CSRF rejects.
	c.Response.Header().Set("Referrer-Policy", "same-origin")
	c.Response.Header().Set("X-Content-Type-Options", "nosniff")
	c.Response.Header().Set("Content-Security-Policy", "default-src 'none'; img-src data:; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	v.CSRF = c.CSRFToken()
	if s.options.Views != nil {
		return s.options.Views.Render(c, status, v)
	}
	var b bytes.Buffer
	if e := defaultView.Execute(&b, v); e != nil {
		return e
	}
	return c.HTML(status, b.String())
}

// hidden constructs a hidden form input.
func hidden(name, value string) ViewField { return ViewField{Name: name, Type: "hidden", Value: value} }

// field constructs a labeled form input.
func field(name, label, kind string) ViewField {
	return ViewField{Name: name, Label: label, Type: kind}
}

// identifierFields constructs inputs for the enabled identifier channels.
func (s *Service) identifierFields(b *viewBuilder) []ViewField {
	kinds := []ViewChoice{}
	if s.options.Email {
		kinds = append(kinds, ViewChoice{Value: "email", Label: b.text("auth.ui.email")})
	}
	if s.options.Phone {
		kinds = append(kinds, ViewChoice{Value: "phone", Label: b.text("auth.ui.phone")})
	}
	return []ViewField{{Name: "kind", Label: b.text("auth.ui.sign_in_method"), Choices: kinds}, field("value", b.text("auth.ui.identifier_label"), "text")}
}

// loginPage renders the login screen.
func (s *Service) loginPage(c *web.Context) error {
	b := viewBuilder{c: c}
	v := ViewData{Title: b.text("auth.ui.sign_in")}
	if s.options.Email || s.options.Phone {
		fields := append(s.identifierFields(&b), field("password", b.text("auth.ui.password"), "password"), ViewField{Name: "remember", Label: b.text("auth.ui.remember_me"), Type: "checkbox", Value: "true"})
		v.Forms = append(v.Forms, ViewForm{s.options.WebPrefix + "/login", b.text("auth.ui.sign_in"), fields})
		v.Links = append(v.Links, ViewLink{b.text("auth.ui.forgot_password"), s.options.WebPrefix + "/password/reset"})
		if s.options.Registration {
			v.Links = append(v.Links, ViewLink{b.text("auth.ui.create_account_link"), s.options.WebPrefix + "/register"})
		}
	}
	for _, name := range s.providerNames() {
		v.Forms = append(v.Forms, ViewForm{s.options.WebPrefix + "/oauth/" + name, b.text("auth.ui.continue_with", map[string]any{"Provider": name}), nil})
	}
	return b.render(s, 200, v)
}

// registrationPage renders the registration screen.
func (s *Service) registrationPage(c *web.Context) error {
	b := viewBuilder{c: c}
	return b.render(s, 200, ViewData{Title: b.text("auth.ui.create_account_title"), Notice: b.text("auth.ui.verify_to_start"), Forms: []ViewForm{{s.options.WebPrefix + "/register", b.text("auth.ui.send_verification"), s.identifierFields(&b)}}, Links: []ViewLink{{b.text("auth.ui.sign_in"), s.options.WebPrefix + "/login"}}})
}

// resetPage renders the password recovery screen.
func (s *Service) resetPage(c *web.Context) error {
	b := viewBuilder{c: c}
	return b.render(s, 200, ViewData{Title: b.text("auth.ui.reset_password_title"), Notice: b.text("auth.ui.recovery_notice"), Forms: []ViewForm{{s.options.WebPrefix + "/password/reset", b.text("auth.ui.send_recovery"), s.identifierFields(&b)}}})
}

// challengePage renders the next authentication challenge.
func (s *Service) challengePage(c *web.Context, result Result) error {
	b := viewBuilder{c: c}
	prefix := s.options.WebPrefix
	v := ViewData{Title: b.text("auth.ui.verify_identity"), Links: []ViewLink{{b.text("auth.ui.sign_in"), prefix + "/login"}}}
	fields := []ViewField{hidden("challenge", result.Challenge), field("code", b.text("auth.ui.verification_code"), "text")}
	switch result.Next {
	case "register_complete":
		v.Title = b.text("auth.ui.choose_password")
		v.Notice = b.text("auth.ui.registration_notice")
		fields = append(fields, field("password", b.text("auth.ui.new_password"), "password"))
		v.Forms = []ViewForm{{prefix + "/register/complete", b.text("auth.ui.create_account"), fields}}
	case "reset_complete":
		v.Title = b.text("auth.ui.reset_password_title")
		fields = append(fields, field("password", b.text("auth.ui.new_password_length"), "password"))
		v.Forms = []ViewForm{{prefix + "/password/reset/complete", b.text("auth.ui.reset_password"), fields}}
	case "identifier_complete":
		v.Forms = []ViewForm{{prefix + "/identifiers/complete", b.text("auth.ui.verify_save"), fields}}
	case "mfa":
		fields = append(fields, ViewField{Name: "recovery", Label: b.text("auth.ui.using_recovery_code"), Type: "checkbox", Value: "true"})
		v.Forms = []ViewForm{{prefix + "/mfa/complete", b.text("auth.ui.continue"), fields}}
	case "enroll_mfa":
		v.Title = b.text("auth.ui.set_up_authenticator")
		v.Notice = b.text("auth.ui.authenticator_required")
		v.Forms = []ViewForm{{prefix + "/mfa/enroll", b.text("auth.ui.set_up_authenticator_button"), []ViewField{hidden("challenge", result.Challenge)}}}
	default:
		return s.respond(c, 200, result)
	}
	return b.render(s, 200, v)
}

// enrollmentPage renders TOTP enrollment material and confirmation controls.
func (s *Service) enrollmentPage(c *web.Context, enrollment Enrollment, challenge string) error {
	b := viewBuilder{c: c}
	v := ViewData{Title: b.text("auth.ui.connect_authenticator"), Notice: b.text("auth.ui.enrollment_notice"), Secret: enrollment.Secret, Forms: []ViewForm{{s.options.WebPrefix + "/mfa/confirm", b.text("auth.ui.confirm_authenticator"), []ViewField{hidden("challenge", challenge), field("code", b.text("auth.ui.authenticator_code"), "text")}}}}
	key, e := otp.NewKeyFromURL(enrollment.URL)
	if e != nil {
		return e
	}
	img, e := key.Image(240, 240)
	if e != nil {
		return e
	}
	var pngData bytes.Buffer
	if e = png.Encode(&pngData, img); e != nil {
		return e
	}
	v.QR = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(pngData.Bytes()))
	return b.render(s, 200, v)
}

// accountPage renders account management for the authenticated principal.
func (s *Service) accountPage(c *web.Context) error {
	b := viewBuilder{c: c}
	p, _ := Current(c.Request.Context())
	prefix := s.options.WebPrefix
	v := ViewData{Title: b.text("auth.ui.account_security"), Notice: b.text("auth.ui.security_notice")}
	if s.options.Email || s.options.Phone {
		v.Forms = append(v.Forms,
			ViewForm{prefix + "/password/confirm", b.text("auth.ui.confirm_identity"), []ViewField{field("password", b.text("auth.ui.current_password"), "password"), field("code", b.text("auth.ui.optional_authenticator_code"), "text")}},
			ViewForm{prefix + "/password/change", b.text("auth.ui.set_new_password"), []ViewField{field("password", b.text("auth.ui.new_password_length"), "password")}},
			ViewForm{prefix + "/identifiers/start", b.text("auth.ui.add_identifier"), s.identifierFields(&b)})
	}
	ids, e := s.Identifiers(c.Request.Context(), p.UserID)
	if e != nil {
		return e
	}
	for _, id := range ids {
		v.Forms = append(v.Forms, ViewForm{prefix + "/identifiers/remove", b.text("auth.ui.remove_identifier", map[string]any{"Identifier": id.Value}), []ViewField{hidden("id", id.ID)}})
	}
	if s.options.MFA != MFADisabled {
		v.Forms = append(v.Forms, ViewForm{prefix + "/mfa/enroll", b.text("auth.ui.set_up_authenticator_button"), nil}, ViewForm{prefix + "/mfa/recovery", b.text("auth.ui.replace_recovery_codes"), nil}, ViewForm{prefix + "/mfa/disable", b.text("auth.ui.remove_authenticator"), nil})
	}
	linked, e := s.ExternalAccounts(c.Request.Context(), p)
	if e != nil {
		return e
	}
	for _, provider := range s.providerNames() {
		v.Forms = append(v.Forms, ViewForm{prefix + "/oauth/" + provider + "/link", b.text("auth.ui.link_provider", map[string]any{"Provider": provider}), nil})
	}
	for _, account := range linked {
		v.Forms = append(v.Forms, ViewForm{prefix + "/providers/unlink", b.text("auth.ui.unlink_provider", map[string]any{"Provider": account.Provider}), []ViewField{hidden("id", account.ID)}})
	}
	sessions, e := s.Sessions(c.Request.Context(), p)
	if e != nil {
		return e
	}
	for _, session := range sessions {
		label := b.text("auth.ui.sign_out_session", map[string]any{"Kind": b.text("auth.ui.guard." + string(session.Kind))})
		if session.ID == p.SessionID {
			label = b.text("auth.ui.sign_out_current")
		}
		v.Forms = append(v.Forms, ViewForm{prefix + "/sessions/revoke", label, []ViewField{hidden("id", session.ID)}})
	}
	v.Forms = append(v.Forms, ViewForm{prefix + "/logout/all", b.text("auth.ui.sign_out_everywhere"), nil})
	return b.render(s, 200, v)
}
