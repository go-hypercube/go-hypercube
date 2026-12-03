package web

import (
	"testing"
	"time"
)

// TestSessionSetDeadlineControlsCookieAndCacheExpiry checks SCS cookie rounding
// without relaxing the exact persisted session deadline.
func TestSessionSetDeadlineControlsCookieAndCacheExpiry(t *testing.T) {
	s := testSite(t)
	deadline := time.Now().Add(30 * 24 * time.Hour).Truncate(time.Second)
	s.Web(func(r *Router) {
		r.Get("/deadline", func(c *Context) error {
			session, err := c.Session()
			if err != nil {
				return err
			}
			session.Put("remember", "yes")
			session.SetDeadline(deadline)
			return c.Text(200, "saved")
		})
	})
	h := prepare(t, s)
	response := request(h, "GET", "/deadline", "", "", nil)
	if response.Code != 200 {
		t.Fatalf("status %d: %s", response.Code, response.Body)
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "hypercube_session" {
			cookieDeadline := time.Unix(deadline.Unix()+1, 0)
			if !cookie.Expires.Equal(cookieDeadline) {
				t.Fatalf("expiry %s, want %s", cookie.Expires, cookieDeadline)
			}
			data, found, err := s.sessions.Store.Find(cookie.Value)
			if err != nil || !found {
				t.Fatalf("stored session: %t %v", found, err)
			}
			expiry, _, err := s.sessions.Codec.Decode(data)
			if err != nil || !expiry.Equal(deadline) {
				t.Fatalf("stored deadline: %s %v", expiry, err)
			}
			return
		}
	}
	t.Fatal("missing session cookie")
}
