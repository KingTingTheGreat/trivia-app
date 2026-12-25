package shared

import (
	"net/http"
	"slices"
	"strings"
	env "trivia-app"

	"github.com/gorilla/websocket"
)

var (
	Upgrader = websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool {
			return slices.Contains([]string{
				"localhost:" + env.Port(),
				"127.0.0.1:" + env.Port(),
				allowedHost(),
			}, r.Host)
		},
	}
)

// allowedHost is the host (and port, if any) from the configured IP, which env.GetIP
// returns with a scheme for IPs and "localhost" but passes anything else through unchanged.
func allowedHost() string {
	ip := env.GetIP()
	if _, host, found := strings.Cut(ip, "://"); found {
		return host
	}
	return ip
}
