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
	Choices []string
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
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>{{.Title}}</title>
<style>body{font:17px/1.6 system-ui,sans-serif;color:#243029;background:#f5f6f2;max-width:42rem;margin:3rem auto;padding:0 1.25rem}h1{line-height:1.2}form{background:white;border:1px solid #d3dbd0;padding:1.5rem;margin:1rem 0}label{display:block;margin:.7rem 0}input:not([type=checkbox]),select{box-sizing:border-box;display:block;width:100%;font:inherit;padding:.6rem;border:1px solid #849381}button{font:inherit;padding:.55rem 1rem;cursor:pointer;background:#294832;color:white;border:0;margin-top:1rem}a{color:#294832}nav{display:flex;gap:1.2rem;flex-wrap:wrap}code{overflow-wrap:anywhere}img{max-width:100%}</style></head>
<body><main><h1>{{.Title}}</h1>{{if .Notice}}<p role="status">{{.Notice}}</p>{{end}}
{{if .QR}}<img src="{{.QR}}" alt="Scan this QR code with your authenticator app">{{end}}
{{if .Secret}}<p>Manual setup key: <code>{{.Secret}}</code></p>{{end}}
{{if .Codes}}<ul>{{range .Codes}}<li><code>{{.}}</code></li>{{end}}</ul>{{end}}
{{$csrf:=.CSRF}}{{range .Forms}}<form method="post" action="{{.Action}}"><input type="hidden" name="_token" value="{{$csrf}}">
{{range .Fields}}{{if eq .Type "hidden"}}<input type="hidden" name="{{.Name}}" value="{{.Value}}">{{else}}<label>{{.Label}}
{{if .Choices}}<select name="{{.Name}}">{{range .Choices}}<option value="{{.}}">{{.}}</option>{{end}}</select>
{{else}}<input name="{{.Name}}" type="{{.Type}}" value="{{.Value}}" {{if eq .Type "password"}}autocomplete="current-password"{{end}}>{{end}}</label>{{end}}{{end}}
<button type="submit">{{.Button}}</button></form>{{end}}
<nav>{{range .Links}}<a href="{{.URL}}">{{.Label}}</a>{{end}}</nav></main></body></html>`))

// render renders a successful authentication screen.
func (s *Service) render(c *web.Context, v ViewData) error { return s.renderStatus(c, 200, v) }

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
func (s *Service) identifierFields() []ViewField {
	kinds := []string{}
	if s.options.Email {
		kinds = append(kinds, "email")
	}
	if s.options.Phone {
		kinds = append(kinds, "phone")
	}
	return []ViewField{{Name: "kind", Label: "Sign-in method", Choices: kinds}, field("value", "Email address or international phone number", "text")}
}

// loginPage renders the login screen.
func (s *Service) loginPage(c *web.Context) error {
	v := ViewData{Title: "Sign in"}
	if s.options.Email || s.options.Phone {
		fields := append(s.identifierFields(), field("password", "Password", "password"), ViewField{Name: "remember", Label: "Remember me", Type: "checkbox", Value: "true"})
		v.Forms = append(v.Forms, ViewForm{s.options.WebPrefix + "/login", "Sign in", fields})
		v.Links = append(v.Links, ViewLink{"Forgot password?", s.options.WebPrefix + "/password/reset"})
		if s.options.Registration {
			v.Links = append(v.Links, ViewLink{"Create an account", s.options.WebPrefix + "/register"})
		}
	}
	for _, name := range s.providerNames() {
		v.Forms = append(v.Forms, ViewForm{s.options.WebPrefix + "/oauth/" + name, "Continue with " + name, nil})
	}
	return s.render(c, v)
}

// registrationPage renders the registration screen.
func (s *Service) registrationPage(c *web.Context) error {
	return s.render(c, ViewData{Title: "Create your account", Notice: "Verify your email address or phone number to get started.", Forms: []ViewForm{{s.options.WebPrefix + "/register", "Send verification code", s.identifierFields()}}, Links: []ViewLink{{"Sign in", s.options.WebPrefix + "/login"}}})
}

// resetPage renders the password recovery screen.
func (s *Service) resetPage(c *web.Context) error {
	return s.render(c, ViewData{Title: "Reset your password", Notice: "If an eligible account exists, we will send a recovery code.", Forms: []ViewForm{{s.options.WebPrefix + "/password/reset", "Send recovery code", s.identifierFields()}}})
}

// challengePage renders the next authentication challenge.
func (s *Service) challengePage(c *web.Context, result Result) error {
	prefix := s.options.WebPrefix
	v := ViewData{Title: "Verify your identity", Links: []ViewLink{{"Sign in", prefix + "/login"}}}
	fields := []ViewField{hidden("challenge", result.Challenge), field("code", "Verification code", "text")}
	switch result.Next {
	case "register_complete":
		v.Title = "Choose your password"
		v.Notice = "Enter the code we sent you and choose a password with 15–128 characters."
		fields = append(fields, field("password", "New password", "password"))
		v.Forms = []ViewForm{{prefix + "/register/complete", "Create account", fields}}
	case "reset_complete":
		v.Title = "Reset your password"
		fields = append(fields, field("password", "New password (15–128 characters)", "password"))
		v.Forms = []ViewForm{{prefix + "/password/reset/complete", "Reset password", fields}}
	case "identifier_complete":
		v.Forms = []ViewForm{{prefix + "/identifiers/complete", "Verify and save", fields}}
	case "mfa":
		fields = append(fields, ViewField{Name: "recovery", Label: "I am using a recovery code", Type: "checkbox", Value: "true"})
		v.Forms = []ViewForm{{prefix + "/mfa/complete", "Continue", fields}}
	case "enroll_mfa":
		v.Title = "Set up an authenticator"
		v.Notice = "Your account requires an authenticator before you can continue."
		v.Forms = []ViewForm{{prefix + "/mfa/enroll", "Set up authenticator", []ViewField{hidden("challenge", result.Challenge)}}}
	default:
		return s.respond(c, 200, result)
	}
	return s.render(c, v)
}

// enrollmentPage renders TOTP enrollment material and confirmation controls.
func (s *Service) enrollmentPage(c *web.Context, enrollment Enrollment, challenge string) error {
	v := ViewData{Title: "Connect your authenticator", Notice: "Scan this code or enter the setup key, then confirm with a code from your authenticator.", Secret: enrollment.Secret, Forms: []ViewForm{{s.options.WebPrefix + "/mfa/confirm", "Confirm authenticator", []ViewField{hidden("challenge", challenge), field("code", "Authenticator code", "text")}}}}
	key, e := otp.NewKeyFromURL(enrollment.URL)
	if e != nil {
		return e
	}
	img, e := key.Image(240, 240)
	if e != nil {
		return e
	}
	var b bytes.Buffer
	if e = png.Encode(&b, img); e != nil {
		return e
	}
	v.QR = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(b.Bytes()))
	return s.render(c, v)
}

// accountPage renders account management for the authenticated principal.
func (s *Service) accountPage(c *web.Context) error {
	p, _ := Current(c.Request.Context())
	prefix := s.options.WebPrefix
	v := ViewData{Title: "Account security", Notice: "Sensitive changes require a recent sign-in. Credential changes sign out existing sessions."}
	if s.options.Email || s.options.Phone {
		v.Forms = append(v.Forms,
			ViewForm{prefix + "/password/confirm", "Confirm your identity", []ViewField{field("password", "Current password", "password"), field("code", "Authenticator code, if enabled", "text")}},
			ViewForm{prefix + "/password/change", "Set a new password", []ViewField{field("password", "New password (15–128 characters)", "password")}},
			ViewForm{prefix + "/identifiers/start", "Add a verified login identifier", s.identifierFields()})
	}
	ids, e := s.Identifiers(c.Request.Context(), p.UserID)
	if e != nil {
		return e
	}
	for _, id := range ids {
		v.Forms = append(v.Forms, ViewForm{prefix + "/identifiers/remove", "Remove " + id.Value, []ViewField{hidden("id", id.ID)}})
	}
	if s.options.MFA != MFADisabled {
		v.Forms = append(v.Forms, ViewForm{prefix + "/mfa/enroll", "Set up authenticator", nil}, ViewForm{prefix + "/mfa/recovery", "Replace recovery codes", nil}, ViewForm{prefix + "/mfa/disable", "Remove authenticator", nil})
	}
	linked, e := s.ExternalAccounts(c.Request.Context(), p)
	if e != nil {
		return e
	}
	for _, provider := range s.providerNames() {
		v.Forms = append(v.Forms, ViewForm{prefix + "/oauth/" + provider + "/link", "Link " + provider, nil})
	}
	for _, account := range linked {
		v.Forms = append(v.Forms, ViewForm{prefix + "/providers/unlink", "Unlink " + account.Provider, []ViewField{hidden("id", account.ID)}})
	}
	sessions, e := s.Sessions(c.Request.Context(), p)
	if e != nil {
		return e
	}
	for _, session := range sessions {
		label := "Sign out " + string(session.Kind) + " session"
		if session.ID == p.SessionID {
			label = "Sign out this session"
		}
		v.Forms = append(v.Forms, ViewForm{prefix + "/sessions/revoke", label, []ViewField{hidden("id", session.ID)}})
	}
	v.Forms = append(v.Forms, ViewForm{prefix + "/logout/all", "Sign out everywhere", nil})
	return s.render(c, v)
}
