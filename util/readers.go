package util

import (
	"io"
	"mime"
	"net/http"
	"net/url"
)

// maxFormBody bounds how much of a DELETE body ParseForm will read.
const maxFormBody = 1 << 20

func RequestedHTMX(r *http.Request) bool {
	return r.Header.Get("Hx-Request") != ""
}

// ParseForm is r.ParseForm plus support for form-encoded bodies on DELETE requests, which
// net/http ignores (it only reads bodies for POST, PUT and PATCH). htmx sends the admin form
// that way so the password stays out of the url, and urls end up in logs and browser history.
//
// Like net/http for POST, body values take precedence over the query string.
func ParseForm(r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return err
	}
	if r.Method != http.MethodDelete || r.Body == nil || r.Body == http.NoBody || r.PostForm == nil || len(r.PostForm) > 0 {
		return nil
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/x-www-form-urlencoded" {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxFormBody))
	if err != nil {
		return err
	}
	vals, err := url.ParseQuery(string(body))
	for k, v := range vals { // keep what parsed even if a later pair was malformed, like net/http
		r.PostForm[k] = append(r.PostForm[k], v...)
		r.Form[k] = append(append([]string(nil), v...), r.Form[k]...)
	}
	return err
}

// ReadValue returns the named value from the query string, falling back to the form body.
func ReadValue(r *http.Request, key string) string {
	if r.Form == nil {
		ParseForm(r)
	}
	if value := r.URL.Query().Get(key); value != "" {
		return value
	}
	return r.FormValue(key)
}
