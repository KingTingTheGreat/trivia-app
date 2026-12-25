package util

import (
	"net/http"
	"time"
	"trivia-app/dlog"
)

const COOKIE_NAME = "trivia-app-token"

func ReadToken(r *http.Request) (string, error) {
	cookie, err := r.Cookie(COOKIE_NAME)
	if err != nil {
		dlog.DLog("no token")
		return "", err
	}

	dlog.DLog("got token", cookie.Value)
	return cookie.Value, nil
}

// WriteToken sets the session cookie. It is HttpOnly (no script reads it), SameSite=Lax, and
// Secure whenever the request arrived over https (directly or through a proxy). Secure is not
// forced because the app is commonly served over plain http on a LAN, where browsers would
// drop a Secure cookie.
func WriteToken(w http.ResponseWriter, r *http.Request, token string) {
	cookie := http.Cookie{
		Name:     COOKIE_NAME,
		Value:    token,
		Path:     "/",
		Expires:  time.Now().Add(24 * time.Hour * 365), // one year expiry
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	}

	http.SetCookie(w, &cookie)
}
