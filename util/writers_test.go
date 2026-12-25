package util

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func htmxRequest() *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("HX-Request", "true")
	return r
}

func TestSuccess(t *testing.T) {
	t.Run("plain request gets a body", func(t *testing.T) {
		rec := httptest.NewRecorder()
		Success(rec, httptest.NewRequest("POST", "/", nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "success" {
			t.Errorf("got %d %q, want 200 \"success\"", rec.Code, rec.Body.String())
		}
	})
	t.Run("htmx request gets no body", func(t *testing.T) {
		rec := httptest.NewRecorder()
		Success(rec, htmxRequest())
		if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
			t.Errorf("got %d %q, want 200 and empty body", rec.Code, rec.Body.String())
		}
	})
}

func TestRedirect(t *testing.T) {
	t.Run("plain request is a 303", func(t *testing.T) {
		rec := httptest.NewRecorder()
		Redirect(rec, httptest.NewRequest("GET", "/", nil), "/play/bob")
		if rec.Code != http.StatusSeeOther {
			t.Errorf("status = %d, want 303", rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "/play/bob" {
			t.Errorf("Location = %q", loc)
		}
		if loc := rec.Header().Get("HX-Location"); loc != "/play/bob" {
			t.Errorf("HX-Location = %q", loc)
		}
	})
	t.Run("htmx request is a 200 with HX-Location", func(t *testing.T) {
		rec := httptest.NewRecorder()
		Redirect(rec, htmxRequest(), "/")
		if rec.Code != http.StatusOK {
			t.Errorf("status = %d, want 200", rec.Code)
		}
		if loc := rec.Header().Get("HX-Location"); loc != "/" {
			t.Errorf("HX-Location = %q", loc)
		}
	})
}

func TestInputError(t *testing.T) {
	t.Run("plain request is a 400 with the message", func(t *testing.T) {
		rec := httptest.NewRecorder()
		InputError(rec, httptest.NewRequest("POST", "/", nil), NOT_FOUND)
		if rec.Code != http.StatusBadRequest || rec.Body.String() != NOT_FOUND {
			t.Errorf("got %d %q", rec.Code, rec.Body.String())
		}
	})
	t.Run("htmx request renders the error component", func(t *testing.T) {
		rec := httptest.NewRecorder()
		InputError(rec, htmxRequest(), "something <bad>")
		body := rec.Body.String()
		if rec.Code != http.StatusOK {
			t.Errorf("status = %d, want 200 so htmx swaps the error in", rec.Code)
		}
		if !strings.Contains(body, "something") {
			t.Errorf("body %q missing the message", body)
		}
		if strings.Contains(body, "<bad>") {
			t.Errorf("body %q did not escape html in the message", body)
		}
	})
}
