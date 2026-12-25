package middleware

import (
	"crypto/subtle"
	"net/http"
	"strings"
	"trivia-app/dlog"
	"trivia-app/handlers"
	"trivia-app/shared"
	"trivia-app/util"
)

func Auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/auth") {
			next.ServeHTTP(w, r)
			return
		}

		util.ParseForm(r)
		// the password is only accepted from the request body, never the url
		password := strings.TrimSpace(r.PostFormValue("password"))
		if password == "" {
			dlog.DLog("unauthorized. no password")
			if util.RequestedHTMX(r) {
				handlers.RenderComponent(w, "error-message.html", util.ErrorData{
					Error: "password is required",
				})
			} else {
				w.WriteHeader(http.StatusUnauthorized)
				w.Write([]byte("password is required"))
			}
			return
		} else if subtle.ConstantTimeCompare([]byte(password), []byte(shared.Password)) != 1 {
			dlog.DLog("unauthorized")
			if util.RequestedHTMX(r) {
				handlers.RenderComponent(w, "error-message.html", util.ErrorData{
					Error: "incorrect password",
				})
			} else {
				w.WriteHeader(http.StatusUnauthorized)
				w.Write([]byte("incorrect password"))
			}
			return
		}

		dlog.DLog("auth success")
		next.ServeHTTP(w, r)
		return
	})
}
