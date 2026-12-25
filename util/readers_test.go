package util

import (
	"net/http"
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

func formReqBody(method, target string, vals url.Values) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(vals.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func TestParseForm_DeleteBody(t *testing.T) {
	t.Run("delete body is read", func(t *testing.T) {
		r := formReqBody("DELETE", "/auth/player", url.Values{"name": {"bob"}, "password": {"pw"}})
		ParseForm(r)
		if got := ReadValue(r, "name"); got != "bob" {
			t.Errorf("name = %q, want bob", got)
		}
		if got := ReadValue(r, "password"); got != "pw" {
			t.Errorf("password = %q, want pw", got)
		}
	})
	t.Run("body wins over query", func(t *testing.T) {
		r := formReqBody("DELETE", "/x?name=query", url.Values{"name": {"body"}})
		ParseForm(r)
		if got := r.FormValue("name"); got != "body" {
			t.Errorf("FormValue = %q, want body", got)
		}
	})
	t.Run("query only still works", func(t *testing.T) {
		r := httptest.NewRequest("DELETE", "/x?name=q", nil)
		ParseForm(r)
		if got := ReadValue(r, "name"); got != "q" {
			t.Errorf("got %q, want q", got)
		}
	})
	t.Run("non-form content type ignored", func(t *testing.T) {
		r := httptest.NewRequest("DELETE", "/x", strings.NewReader("name=bob"))
		r.Header.Set("Content-Type", "text/plain")
		ParseForm(r)
		if got := ReadValue(r, "name"); got != "" {
			t.Errorf("got %q, want empty", got)
		}
	})
	t.Run("empty body", func(t *testing.T) {
		r := httptest.NewRequest("DELETE", "/x", nil)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		ParseForm(r)
		if got := ReadValue(r, "name"); got != "" {
			t.Errorf("got %q, want empty", got)
		}
	})
	t.Run("oversized body is capped", func(t *testing.T) {
		big := "name=" + strings.Repeat("a", 2<<20)
		r := httptest.NewRequest("DELETE", "/x", strings.NewReader(big))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		ParseForm(r)
		if got := ReadValue(r, "name"); len(got) > 1<<20 {
			t.Errorf("read %d bytes, cap is 1 MiB", len(got))
		}
	})
	t.Run("post and put unchanged", func(t *testing.T) {
		for _, m := range []string{"POST", "PUT"} {
			r := formReqBody(m, "/x", url.Values{"name": {"bob"}})
			ParseForm(r)
			if got := ReadValue(r, "name"); got != "bob" {
				t.Errorf("%s: got %q, want bob", m, got)
			}
		}
	})
	t.Run("ReadValue parses on its own", func(t *testing.T) {
		r := formReqBody("DELETE", "/x", url.Values{"name": {"bob"}})
		if got := ReadValue(r, "name"); got != "bob" {
			t.Errorf("got %q, want bob", got)
		}
	})
}
