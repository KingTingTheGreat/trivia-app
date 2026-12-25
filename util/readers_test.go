package util

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestRequestedHTMX(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	if RequestedHTMX(r) {
		t.Error("plain request reported as htmx")
	}
	r.Header.Set("HX-Request", "true")
	if !RequestedHTMX(r) {
		t.Error("request with HX-Request header not reported as htmx")
	}
}

func TestReadValue(t *testing.T) {
	form := func(vals url.Values) *strings.Reader { return strings.NewReader(vals.Encode()) }

	t.Run("query string", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/?name=bob", nil)
		if got := ReadValue(r, "name"); got != "bob" {
			t.Errorf("got %q, want bob", got)
		}
	})
	t.Run("form body", func(t *testing.T) {
		r := httptest.NewRequest("POST", "/", form(url.Values{"name": {"carol"}}))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if got := ReadValue(r, "name"); got != "carol" {
			t.Errorf("got %q, want carol", got)
		}
	})
	t.Run("query wins over body", func(t *testing.T) {
		r := httptest.NewRequest("POST", "/?name=query", form(url.Values{"name": {"body"}}))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if got := ReadValue(r, "name"); got != "query" {
			t.Errorf("got %q, want query", got)
		}
	})
	t.Run("missing", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/", nil)
		if got := ReadValue(r, "name"); got != "" {
			t.Errorf("got %q, want empty", got)
		}
	})
	t.Run("url encoded", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/?name=a%20b%26c", nil)
		if got := ReadValue(r, "name"); got != "a b&c" {
			t.Errorf("got %q, want %q", got, "a b&c")
		}
	})
}
