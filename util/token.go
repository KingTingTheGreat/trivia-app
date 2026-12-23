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

func WriteToken(w http.ResponseWriter, token string) {
	cookie := http.Cookie{
		Name:    COOKIE_NAME,
		Value:   token,
		Expires: time.Now().Add(24 * time.Hour * 365), // one year expiry
	}

	http.SetCookie(w, &cookie)
}
