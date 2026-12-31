package web

import (
	"net/http"
	"time"

	"github.com/go-hypercube/go-hypercube/appkey"
	"github.com/gorilla/securecookie"
)

// WithCSRFKeys selects application-derived current and retained CSRF keys.
func WithCSRFKeys(keys appkey.Set) Option {
	return func(o *Options) { o.CSRFKeys = keys; o.CSRFKey, _ = keys.Key(keys.ActiveID()) }
}

// rotateCSRFCookie authenticates retained cookies before re-signing their unchanged token.
// Normal Gorilla middleware still validates origins and request tokens.
func (s *Server) rotateCSRFCookie(next http.Handler) http.Handler {
	keys := s.config.CSRFKeys
	if len(keys.IDs()) < 2 {
		return next
	}
	codecs := make([]*securecookie.SecureCookie, 0, len(keys.IDs()))
	for _, id := range keys.IDs() {
		key, _ := keys.Key(id)
		codec := securecookie.New(key, nil)
		codec.SetSerializer(securecookie.JSONEncoder{})
		codec.MaxAge(12 * 60 * 60)
		codecs = append(codecs, codec)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const name = "_gorilla_csrf"
		var cookie *http.Cookie
		count := 0
		for _, c := range r.Cookies() {
			if c.Name == name {
				cookie = c
				count++
			}
		}
		if count != 1 {
			next.ServeHTTP(w, r)
			return
		}
		var token []byte
		if codecs[0].Decode(name, cookie.Value, &token) == nil {
			next.ServeHTTP(w, r)
			return
		}
		for _, codec := range codecs[1:] {
			if codec.Decode(name, cookie.Value, &token) != nil || len(token) != 32 {
				continue
			}
			encoded, err := codecs[0].Encode(name, token)
			if err != nil {
				break
			}
			clone := r.Clone(r.Context())
			clone.Header.Del("Cookie")
			for _, c := range r.Cookies() {
				if c.Name == name {
					copy := *c
					copy.Value = encoded
					c = &copy
				}
				clone.AddCookie(c)
			}
			http.SetCookie(w, &http.Cookie{Name: name, Value: encoded, Path: "/", Secure: !s.config.Development, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 12 * 60 * 60, Expires: time.Now().Add(12 * time.Hour)})
			next.ServeHTTP(w, clone)
			return
		}
		next.ServeHTTP(w, r)
	})
}
