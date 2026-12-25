package util

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestWriteToken(t *testing.T) {
	rec := httptest.NewRecorder()
	before := time.Now()
	WriteToken(rec, httptest.NewRequest("GET", "/", nil), "abc-123")

	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("got %d cookies, want 1", len(cookies))
	}
	c := cookies[0]
	if c.Name != COOKIE_NAME || c.Value != "abc-123" {
		t.Errorf("cookie = %s=%s, want %s=abc-123", c.Name, c.Value, COOKIE_NAME)
	}
	// roughly one year; allow a day of slack
	want := before.Add(365 * 24 * time.Hour)
	if c.Expires.Before(want.Add(-24*time.Hour)) || c.Expires.After(want.Add(24*time.Hour)) {
		t.Errorf("cookie expires %v, want about %v", c.Expires, want)
	}
}

func TestReadToken(t *testing.T) {
	t.Run("present", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/", nil)
		r.AddCookie(&http.Cookie{Name: COOKIE_NAME, Value: "tok"})
		got, err := ReadToken(r)
		if err != nil || got != "tok" {
			t.Errorf("ReadToken = (%q, %v), want (tok, nil)", got, err)
		}
	})
	t.Run("missing", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/", nil)
		got, err := ReadToken(r)
		if err == nil || got != "" {
			t.Errorf("ReadToken = (%q, %v), want (\"\", error)", got, err)
		}
	})
	t.Run("other cookies ignored", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/", nil)
		r.AddCookie(&http.Cookie{Name: "something-else", Value: "x"})
		if _, err := ReadToken(r); err == nil {
			t.Error("expected error when only unrelated cookies are present")
		}
	})
}

func TestTokenRoundTrip(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteToken(rec, httptest.NewRequest("GET", "/", nil), "round-trip")

	r := httptest.NewRequest("GET", "/", nil)
	for _, c := range rec.Result().Cookies() {
		r.AddCookie(c)
	}
	got, err := ReadToken(r)
	if err != nil || got != "round-trip" {
		t.Errorf("ReadToken = (%q, %v)", got, err)
	}
}

func TestWriteToken_CookieFlags(t *testing.T) {
	cookie := func(r *http.Request) *http.Cookie {
		rec := httptest.NewRecorder()
		WriteToken(rec, r, "tok")
		return rec.Result().Cookies()[0]
	}

	t.Run("plain http", func(t *testing.T) {
		c := cookie(httptest.NewRequest("GET", "/", nil))
		if !c.HttpOnly {
			t.Error("cookie is not HttpOnly")
		}
		if c.SameSite != http.SameSiteLaxMode {
			t.Errorf("SameSite = %v, want Lax", c.SameSite)
		}
		if c.Path != "/" {
			t.Errorf("Path = %q, want /", c.Path)
		}
		if c.Secure {
			t.Error("cookie is Secure over plain http; browsers would drop it on a LAN")
		}
	})
	t.Run("tls", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/", nil)
		r.TLS = &tls.ConnectionState{}
		if !cookie(r).Secure {
			t.Error("cookie not Secure over tls")
		}
	})
	t.Run("behind a tls proxy", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("X-Forwarded-Proto", "https")
		if !cookie(r).Secure {
			t.Error("cookie not Secure behind an https proxy")
		}
	})
}
