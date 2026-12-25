package middleware

import (
	"log"
	"net/http"
	"time"
)

func Logger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		next.ServeHTTP(w, r)

		log.Println(r.Method, redactedURL(r), time.Since(start))
	})
}

// redactedURL is the request url with any password query value masked, so a password sent in
// the url by mistake (the server rejects it, but the attempt still shows up here) is not logged.
func redactedURL(r *http.Request) string {
	if !r.URL.Query().Has("password") {
		return r.URL.String()
	}
	u := *r.URL
	q := u.Query()
	q.Set("password", "REDACTED")
	u.RawQuery = q.Encode()
	return u.String()
}
