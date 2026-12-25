1. Rejected websocket verification retries. buzz.go returns without a close frame when verification fails (lines 75, 81, 87, 94). The browser sees code 1006, so htmx retries up to 5 times with backoff before the player is sent home. I suggested sending a policy-violation close code on those paths. It was never done.
2. The admin password gets logged. middleware/logger.go logs r.URL, which includes the query string. DELETE /auth/player has to pass password in the query, because net/http doesn't parse DELETE bodies. Every player removal therefore writes the password to the server log. It also ends up in browser history and any proxy logs.
3. The token cookie has no HttpOnly, SameSite or Secure. I offered to add them earlier, and it wasn't done.
4. Smaller auth gaps. The password is compared with !=, which isn't constant-time. There is no rate limiting on /auth/*.

Robustness
5. A stalled client can still slow things down. The 5s write deadline bounds a dead connection, but writes are serial. In ResetBuzzers the store goroutine pays up to 5s per stalled player. In WriteToAll the store lock is held for the same time, which also delays new connections.
6. Template errors are swallowed. RenderTemplate and RenderComponent log the error and return, so the browser gets a half-rendered page. That is how the earlier truncated play page went unnoticed. They also re-parse every template on every call.
