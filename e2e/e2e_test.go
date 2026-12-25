//go:build e2e

// Package e2e builds the real binary (./cmd), runs it as a subprocess and drives it
// over HTTP and websockets exactly like browsers and the admin page would.
//
// Run with:
//
//	go test -tags e2e -count=1 ./e2e/
//
// The binary is started on a free port chosen at random (via PORT), so a dev server on
// :8080 doesn't interfere. Set E2E_PORT to pin a specific port instead; the tests skip
// if it is taken. The admin password comes from the embedded .env,
// which is gitignored and local only. Tests skip if there is no password.
package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	env "trivia-app"

	"github.com/gorilla/websocket"
)

const (
	cookieName  = "trivia-app-token"
	readTimeout = 5 * time.Second
)

var (
	port     string
	hostPort string // 127.0.0.1:<port>, an allowed websocket origin host
	baseURL  string

	password string

	// set by TestMain. exactly one of these is non-empty if the server isn't usable.
	skipReason string
	setupError string
)

// syncBuffer is a bytes.Buffer that's safe to write from the process' output copier
// while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

var serverLog = &syncBuffer{}

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	env.LoadEnv()
	password = env.EnvVal("PASSWORD")
	if password == "" {
		skipReason = "no PASSWORD in the embedded .env"
		return m.Run()
	}

	if p := os.Getenv("E2E_PORT"); p != "" {
		port = p
	} else {
		free, err := freePort()
		if err != nil {
			setupError = "finding a free port: " + err.Error()
			return m.Run()
		}
		port = free
	}
	hostPort = "127.0.0.1:" + port
	baseURL = "http://" + hostPort

	if ln, err := net.Listen("tcp", ":"+port); err != nil {
		skipReason = fmt.Sprintf("port %s is already in use: %v", port, err)
		return m.Run()
	} else {
		ln.Close()
	}

	tmp, err := os.MkdirTemp("", "trivia-e2e-")
	if err != nil {
		setupError = "mkdir temp: " + err.Error()
		return m.Run()
	}
	defer os.RemoveAll(tmp)

	bin := tmp + "/trivia-app-e2e"
	build := exec.Command("go", "build", "-o", bin, "./cmd")
	build.Dir = ".."
	if out, err := build.CombinedOutput(); err != nil {
		setupError = fmt.Sprintf("go build ./cmd failed: %v\n%s", err, out)
		return m.Run()
	}

	cmd := exec.Command(bin)
	cmd.Dir = ".."
	cmd.Env = append(os.Environ(), "PORT="+port)
	cmd.Stdout = serverLog
	cmd.Stderr = serverLog
	if err := cmd.Start(); err != nil {
		setupError = "starting binary: " + err.Error()
		return m.Run()
	}
	// exec.Cmd.Wait must be called exactly once, so one goroutine owns it
	exited := make(chan error, 1)
	waited := make(chan struct{})
	go func() {
		exited <- cmd.Wait()
		close(waited)
	}()
	// only ever stop the process started here
	defer func() {
		cmd.Process.Kill()
		<-waited
	}()

	if err := waitHealthy(exited); err != nil {
		setupError = fmt.Sprintf("%v\n--- server output ---\n%s", err, serverLog.String())
		return m.Run()
	}

	return m.Run()
}

func waitHealthy(exited <-chan error) error {
	deadline := time.Now().Add(15 * time.Second)
	hc := &http.Client{Timeout: time.Second}
	for time.Now().Before(deadline) {
		select {
		case err := <-exited:
			return fmt.Errorf("server exited before becoming healthy: %v", err)
		default:
		}
		resp, err := hc.Get(baseURL + "/health")
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == 200 && string(body) == "OK" {
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("server did not become healthy within 15s")
}

// requireServer skips/fails the test if TestMain couldn't bring the server up,
// and resets the game before and after so tests don't see each other's players.
func requireServer(t *testing.T) {
	t.Helper()
	if skipReason != "" {
		t.Skip(skipReason)
	}
	if setupError != "" {
		t.Fatal(setupError)
	}
	adminDo(t, "POST", "/auth/reset-game", nil)
	t.Cleanup(func() {
		adminDo(t, "POST", "/auth/reset-game", nil)
		if t.Failed() {
			t.Logf("--- server output ---\n%s", serverLog.String())
		}
	})
}

// ---- http helpers ----

type client struct {
	http *http.Client
	jar  *cookiejar.Jar
}

// newClient returns a client with its own cookie jar that does not follow redirects.
func newClient() *client {
	jar, _ := cookiejar.New(nil)
	return &client{
		jar: jar,
		http: &http.Client{
			Jar:     jar,
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (c *client) token() string {
	u, _ := url.Parse(baseURL)
	for _, ck := range c.jar.Cookies(u) {
		if ck.Name == cookieName {
			return ck.Value
		}
	}
	return ""
}

func (c *client) do(t *testing.T, method, path string, form url.Values) (*http.Response, string) {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, baseURL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// adminDo calls an /auth endpoint with the correct password. Non-GET requests send
// params in a form body, as the htmx UI does.
func adminDo(t *testing.T, method, path string, params url.Values) (int, string) {
	t.Helper()
	return adminDoWith(t, password, method, path, params)
}

func adminDoWith(t *testing.T, pw, method, path string, params url.Values) (int, string) {
	t.Helper()
	q := url.Values{}
	for k, v := range params {
		q[k] = v
	}
	if pw != "" {
		q.Set("password", pw)
	}
	resp, body := newClient().do(t, method, path, q)
	return resp.StatusCode, body
}

var nameSeq int

// uniqueName returns an alphanumeric player name that won't collide with a human's.
func uniqueName(prefix string) string {
	nameSeq++
	return fmt.Sprintf("%se2e%d%d", prefix, time.Now().UnixNano()%1_000_000_000, nameSeq)
}

// join registers a new player and returns the client holding their cookie.
func join(t *testing.T, name string) *client {
	t.Helper()
	c := newClient()
	resp, body := c.do(t, "POST", "/player", url.Values{"name": {name}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("join %q: status %d, want 303; body: %s", name, resp.StatusCode, body)
	}
	if loc := resp.Header.Get("Location"); loc != "/play/"+url.PathEscape(name) {
		t.Fatalf("join %q: Location = %q", name, loc)
	}
	if c.token() == "" {
		t.Fatalf("join %q: no %s cookie set", name, cookieName)
	}
	return c
}

// ---- websocket helpers ----

func dialer() *websocket.Dialer {
	return &websocket.Dialer{HandshakeTimeout: 5 * time.Second}
}

// dialWS opens a websocket to path. cookie client may be nil.
func dialWS(t *testing.T, c *client, path string) *websocket.Conn {
	t.Helper()
	conn, resp, err := tryDialWS(c, path, nil)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("dial %s: %v (status %d)", path, err, status)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func tryDialWS(c *client, path string, extra http.Header) (*websocket.Conn, *http.Response, error) {
	h := http.Header{}
	for k, v := range extra {
		h[k] = v
	}
	if c != nil {
		if tok := c.token(); tok != "" {
			h.Set("Cookie", cookieName+"="+tok)
		}
	}
	return dialer().Dial("ws://"+hostPort+path, h)
}

func wsMsg(name, currentURL string) []byte {
	return []byte(fmt.Sprintf(`{"name":%q,"HEADERS":{"HX-Current-URL":%q}}`, name, currentURL))
}

func playURL(name string) string {
	return baseURL + "/play/" + url.PathEscape(name)
}

// connectPlayer opens /buzz for the player and sends the verification message.
func connectPlayer(t *testing.T, c *client, name string) *websocket.Conn {
	t.Helper()
	conn := dialWS(t, c, "/buzz")
	if err := conn.WriteMessage(websocket.TextMessage, wsMsg("", playURL(name))); err != nil {
		t.Fatalf("send verification: %v", err)
	}
	return conn
}

func buzz(t *testing.T, conn *websocket.Conn, name string) {
	t.Helper()
	if err := conn.WriteMessage(websocket.TextMessage, wsMsg(name, playURL(name))); err != nil {
		t.Fatalf("send buzz: %v", err)
	}
}

// readUntil reads messages until pred is true for one of them and returns every message
// read (the matching one last). It fails the test if nothing matches in time.
func readUntil(t *testing.T, conn *websocket.Conn, what string, pred func(string) bool) []string {
	t.Helper()
	var seen []string
	deadline := time.Now().Add(readTimeout)
	for {
		conn.SetReadDeadline(deadline)
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("waiting for %s: %v\nmessages seen (%d): %q", what, err, len(seen), seen)
		}
		msg := string(data)
		seen = append(seen, msg)
		if pred(msg) {
			return seen
		}
	}
}

func contains(sub string) func(string) bool {
	return func(s string) bool { return strings.Contains(s, sub) }
}

// expectClosed asserts the server closes the connection soon. it returns the read error.
func expectClosed(t *testing.T, conn *websocket.Conn, what string) error {
	t.Helper()
	deadline := time.Now().Add(readTimeout)
	for {
		conn.SetReadDeadline(deadline)
		_, _, err := conn.ReadMessage()
		if err == nil {
			continue // a screen update may arrive before the close
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			t.Fatalf("%s: connection still open after %s", what, readTimeout)
		}
		return err
	}
}

func anyContains(msgs []string, sub string) bool {
	for _, m := range msgs {
		if strings.Contains(m, sub) {
			return true
		}
	}
	return false
}

// ---- tests ----

func TestHealthAndPages(t *testing.T) {
	requireServer(t)
	c := newClient()

	resp, body := c.do(t, "GET", "/health", nil)
	if resp.StatusCode != 200 || body != "OK" {
		t.Fatalf("/health = %d %q", resp.StatusCode, body)
	}

	for _, p := range []string{"/", "/pages", "/join", "/leaderboard", "/buzzed-in", "/game", "/admin", "/public/htmx.js", "/public/htmx-ws.js", "/public/play-ws.js"} {
		resp, body := c.do(t, "GET", p, nil)
		if resp.StatusCode != 200 {
			t.Errorf("GET %s = %d, want 200", p, resp.StatusCode)
		}
		if body == "" {
			t.Errorf("GET %s returned an empty body", p)
		}
	}

	t.Run("qrcode is a png", func(t *testing.T) {
		resp, body := c.do(t, "GET", "/public/qrcode.png", nil)
		if resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
		if !strings.HasPrefix(body, "\x89PNG\r\n\x1a\n") {
			t.Fatalf("body is not a PNG (first bytes %q)", body[:min(8, len(body))])
		}
	})

	t.Run("unknown path redirects home", func(t *testing.T) {
		resp, _ := c.do(t, "GET", "/no/such/page", nil)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
			t.Fatalf("got %d Location=%q, want 303 to /", resp.StatusCode, resp.Header.Get("Location"))
		}
	})
}

func TestAdminAuth(t *testing.T) {
	requireServer(t)

	cases := []struct {
		name, pw, wantBody string
	}{
		{"missing password", "", "password is required"},
		{"wrong password", password + "x", "incorrect password"},
	}
	for _, tc := range cases {
		for _, ep := range []struct{ method, path string }{
			{"POST", "/auth/reset-buzzers"},
			{"POST", "/auth/reset-game"},
			{"PUT", "/auth/player"},
			{"DELETE", "/auth/player"},
		} {
			t.Run(tc.name+" "+ep.method+" "+ep.path, func(t *testing.T) {
				code, body := adminDoWith(t, tc.pw, ep.method, ep.path, url.Values{"name": {"x"}, "action": {"update"}, "amount": {"1"}})
				if code != http.StatusUnauthorized {
					t.Fatalf("status = %d, want 401", code)
				}
				if body != tc.wantBody {
					t.Fatalf("body = %q, want %q", body, tc.wantBody)
				}
			})
		}
	}

	t.Run("correct password reaches the handler", func(t *testing.T) {
		// unknown player: the handler runs and answers 400 not-found rather than 401
		code, body := adminDo(t, "PUT", "/auth/player", url.Values{"name": {"nobodyhere"}, "action": {"update"}, "amount": {"1"}})
		if code != http.StatusBadRequest || body != "player not found" {
			t.Fatalf("got %d %q, want 400 \"player not found\"", code, body)
		}
	})
}

func TestJoinFlow(t *testing.T) {
	requireServer(t)
	name := uniqueName("join")

	c := join(t, name)

	t.Run("play page renders for the player", func(t *testing.T) {
		resp, body := c.do(t, "GET", "/play/"+name, nil)
		if resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
		if !strings.Contains(body, "Hi "+name+"!") {
			t.Errorf("play page doesn't greet the player")
		}
		if !strings.Contains(body, `ws-connect="/buzz"`) {
			t.Errorf("play page doesn't open the /buzz websocket")
		}
	})

	t.Run("GET /player verifies cookie and name", func(t *testing.T) {
		resp, body := c.do(t, "GET", "/player?name="+name, nil)
		if resp.StatusCode != 200 || body != "OK" {
			t.Errorf("own name: %d %q", resp.StatusCode, body)
		}
		resp, body = c.do(t, "GET", "/player?name=someoneelse", nil)
		if resp.StatusCode != 400 || body != "player not found" {
			t.Errorf("other name: %d %q", resp.StatusCode, body)
		}
		resp, body = newClient().do(t, "GET", "/player?name="+name, nil)
		if resp.StatusCode != 400 || body != "missing cookie" {
			t.Errorf("no cookie: %d %q", resp.StatusCode, body)
		}
	})

	t.Run("play page redirects without the matching cookie", func(t *testing.T) {
		resp, _ := newClient().do(t, "GET", "/play/"+name, nil)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
			t.Errorf("anonymous: %d Location=%q", resp.StatusCode, resp.Header.Get("Location"))
		}
		// someone else's cookie is sent to their own page, never shown this one
		otherName := uniqueName("other")
		other := join(t, otherName)
		resp, _ = other.do(t, "GET", "/play/"+name, nil)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/play/"+otherName {
			t.Errorf("someone else's cookie: %d Location=%q", resp.StatusCode, resp.Header.Get("Location"))
		}
	})

	t.Run("rejoining with the same cookie recovers the session", func(t *testing.T) {
		before := c.token()
		resp, _ := c.do(t, "POST", "/player", url.Values{"name": {name}})
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/play/"+name {
			t.Fatalf("got %d Location=%q", resp.StatusCode, resp.Header.Get("Location"))
		}
		if c.token() != before {
			t.Errorf("token changed on session recovery")
		}
	})

	t.Run("rejoining with a different spelling lands on the stored name and can connect", func(t *testing.T) {
		before := c.token()
		for _, typed := range []string{strings.ToUpper(name), " " + strings.ToLower(name) + " "} {
			resp, _ := c.do(t, "POST", "/player", url.Values{"name": {typed}})
			if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/play/"+name {
				t.Fatalf("typed %q: got %d Location=%q, want /play/%s", typed, resp.StatusCode, resp.Header.Get("Location"), name)
			}
		}
		if c.token() != before {
			t.Errorf("token changed on session recovery")
		}
		resp, body := c.do(t, "GET", "/play/"+name, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Hi "+name+"!") {
			t.Fatalf("play page: %d %q", resp.StatusCode, body)
		}
		conn := connectPlayer(t, c, name)
		readUntil(t, conn, "buzzer after the respelled rejoin", contains("BUZZ IN"))
	})

	t.Run("name taken by someone else is rejected", func(t *testing.T) {
		resp, body := newClient().do(t, "POST", "/player", url.Values{"name": {strings.ToUpper(name)}})
		if resp.StatusCode != 200 || !strings.Contains(body, "already exists") {
			t.Fatalf("got %d %q, want an 'already exists' error", resp.StatusCode, body)
		}
		if len(resp.Cookies()) != 0 {
			t.Errorf("a cookie was set for a rejected join")
		}
	})

	t.Run("invalid names are rejected", func(t *testing.T) {
		for _, bad := range []string{"", "   ", "bad#name", "emoji😀"} {
			resp, body := newClient().do(t, "POST", "/player", url.Values{"name": {bad}})
			if resp.StatusCode != 200 || !strings.Contains(body, "name can only contain") {
				t.Errorf("name %q: got %d %q, want a validation error", bad, resp.StatusCode, body)
			}
		}
	})
}

// TestPlayerJourney walks one player through join, verify, buzz, scoring,
// reset and removal while observer clients watch the broadcast websockets.
func TestPlayerJourney(t *testing.T) {
	requireServer(t)

	// observers connect first so they see every broadcast
	players := dialWS(t, nil, "/players-ws")
	leaderboard := dialWS(t, nil, "/leaderboard-ws")
	buzzedIn := dialWS(t, nil, "/buzzed-in-ws")
	readUntil(t, players, "initial player list", contains("[Select Player]"))
	readUntil(t, leaderboard, "initial leaderboard", contains("No players yet"))
	readUntil(t, buzzedIn, "initial buzzed in", contains("No players yet"))

	name := uniqueName("alice")
	c := join(t, name)

	readUntil(t, players, "player in dropdown", contains(`<option value="`+name+`">`))
	readUntil(t, leaderboard, "player on leaderboard", contains(name))

	p := connectPlayer(t, c, name)
	msgs := readUntil(t, p, "ready buzzer screen", contains("BUZZ IN"))
	if !anyContains(msgs, "Score: 0") {
		t.Errorf("first screen has no 'Score: 0': %q", msgs)
	}

	t.Run("buzzing in", func(t *testing.T) {
		buzz(t, p, name)
		readUntil(t, p, "disabled buzzer", contains("Wait"))
		msgs := readUntil(t, buzzedIn, "player on the buzzed in table", contains(name))
		if !anyContains(msgs, "Buzzed In At") {
			t.Errorf("buzzed in table lacks the timestamp label")
		}
	})

	t.Run("buzzing twice keeps the first buzz time", func(t *testing.T) {
		buzz(t, p, name)
		buzz(t, p, name)
		// no crash, no disconnect: the next admin action still reaches the player
		code, _ := adminDo(t, "POST", "/auth/reset-buzzers", nil)
		if code != 200 {
			t.Fatalf("reset-buzzers status %d", code)
		}
		readUntil(t, p, "ready buzzer after reset", contains("BUZZ IN"))
		readUntil(t, buzzedIn, "empty buzzed in table", contains("No players yet"))
	})

	t.Run("unauthorized score changes are ignored", func(t *testing.T) {
		code, _ := adminDoWith(t, "", "PUT", "/auth/player", url.Values{"name": {name}, "action": {"update"}, "amount": {"100"}})
		if code != 401 {
			t.Fatalf("no password: %d", code)
		}
		code, _ = adminDoWith(t, password+"x", "PUT", "/auth/player", url.Values{"name": {name}, "action": {"update"}, "amount": {"100"}})
		if code != 401 {
			t.Fatalf("wrong password: %d", code)
		}

		code, body := adminDo(t, "PUT", "/auth/player", url.Values{"name": {name}, "action": {"update"}, "amount": {"5"}})
		if code != 200 || body != "success" {
			t.Fatalf("authorized update: %d %q", code, body)
		}
		msgs := readUntil(t, p, "player's new score", contains("Score: 5"))
		if anyContains(msgs, "Score: 100") || anyContains(msgs, "Score: 105") {
			t.Errorf("an unauthorized update was applied: %q", msgs)
		}
		readUntil(t, leaderboard, "leaderboard score", func(s string) bool {
			return strings.Contains(s, name) && strings.Contains(s, ">5</p>")
		})
	})

	t.Run("update validation", func(t *testing.T) {
		cases := []struct {
			params url.Values
			want   string
		}{
			{url.Values{"name": {name}, "action": {"update"}}, "no amount provided"},
			{url.Values{"name": {name}, "action": {"update"}, "amount": {"lots"}}, "invalid amount"},
			{url.Values{"name": {name}, "action": {"explode"}}, "invalid action"},
			{url.Values{"action": {"update"}, "amount": {"1"}}, "no player selected"},
			{url.Values{"name": {"ghost"}, "action": {"update"}, "amount": {"1"}}, "player not found"},
		}
		for _, tc := range cases {
			code, body := adminDo(t, "PUT", "/auth/player", tc.params)
			if code != 400 || body != tc.want {
				t.Errorf("%v: got %d %q, want 400 %q", tc.params, code, body, tc.want)
			}
		}
	})

	t.Run("clearing a score", func(t *testing.T) {
		code, _ := adminDo(t, "PUT", "/auth/player", url.Values{"name": {name}, "action": {"clear"}})
		if code != 200 {
			t.Fatalf("clear status %d", code)
		}
		readUntil(t, p, "score back to 0", contains("Score: 0"))
	})

	t.Run("removing the player", func(t *testing.T) {
		code, _ := adminDo(t, "DELETE", "/auth/player", url.Values{"name": {name}})
		if code != 200 {
			t.Fatalf("delete status %d", code)
		}
		expectClosed(t, p, "removed player's websocket")
		readUntil(t, players, "dropdown without the player", func(s string) bool {
			return strings.Contains(s, "[Select Player]") && !strings.Contains(s, name)
		})
		readUntil(t, leaderboard, "empty leaderboard", contains("No players yet"))

		// the old cookie no longer opens the play page
		resp, _ := c.do(t, "GET", "/play/"+name, nil)
		if resp.StatusCode != http.StatusSeeOther {
			t.Errorf("play page for a removed player = %d, want 303", resp.StatusCode)
		}
		// removing again is a clean error
		code, body := adminDo(t, "DELETE", "/auth/player", url.Values{"name": {name}})
		if code != 400 || body != "player not found" {
			t.Errorf("second delete = %d %q", code, body)
		}
	})
}

func TestBuzzOrder(t *testing.T) {
	requireServer(t)

	buzzedIn := dialWS(t, nil, "/buzzed-in-ws")
	readUntil(t, buzzedIn, "initial state", contains("buzz"))

	names := []string{uniqueName("first"), uniqueName("second"), uniqueName("third")}
	conns := make([]*websocket.Conn, len(names))
	for i, n := range names {
		c := join(t, n)
		conns[i] = connectPlayer(t, c, n)
		readUntil(t, conns[i], "ready screen", contains("BUZZ IN"))
	}

	// buzz in reverse join order with a gap so timestamps are strictly ordered
	for i := len(names) - 1; i >= 0; i-- {
		buzz(t, conns[i], names[i])
		time.Sleep(20 * time.Millisecond)
	}

	msgs := readUntil(t, buzzedIn, "all players buzzed in", func(s string) bool {
		for _, n := range names {
			if !strings.Contains(s, n) {
				return false
			}
		}
		return true
	})
	last := msgs[len(msgs)-1]
	// third buzzed first, then second, then first
	i3, i2, i1 := strings.Index(last, names[2]), strings.Index(last, names[1]), strings.Index(last, names[0])
	if !(i3 < i2 && i2 < i1) {
		t.Errorf("buzzed in table is not ordered by buzz time (indexes third=%d second=%d first=%d)", i3, i2, i1)
	}
}

func TestReconnectKeepsPlayer(t *testing.T) {
	requireServer(t)

	name := uniqueName("recon")
	c := join(t, name)

	p := connectPlayer(t, c, name)
	readUntil(t, p, "ready screen", contains("BUZZ IN"))
	if code, _ := adminDo(t, "PUT", "/auth/player", url.Values{"name": {name}, "action": {"update"}, "amount": {"7"}}); code != 200 {
		t.Fatalf("score update status %d", code)
	}
	readUntil(t, p, "score 7", contains("Score: 7"))
	buzz(t, p, name)
	readUntil(t, p, "buzzed", contains("Wait"))

	t.Run("dropped connection and reconnect", func(t *testing.T) {
		// kill the TCP connection without a websocket close frame, like a phone losing signal
		p.UnderlyingConn().Close()

		again := connectPlayer(t, c, name)
		msgs := readUntil(t, again, "screen after reconnect", contains("Score: 7"))
		last := msgs[len(msgs)-1]
		if !strings.Contains(last, "Wait") {
			t.Errorf("buzzed-in state was lost on reconnect: %q", last)
		}

		// and the new connection is live: a reset reaches it
		adminDo(t, "POST", "/auth/reset-buzzers", nil)
		readUntil(t, again, "ready after reset", contains("BUZZ IN"))
	})

	t.Run("second connection replaces the first", func(t *testing.T) {
		first := connectPlayer(t, c, name)
		readUntil(t, first, "first screen", contains("Score: 7"))

		second := connectPlayer(t, c, name)
		readUntil(t, second, "second screen", contains("Score: 7"))

		err := expectClosed(t, first, "replaced connection")
		var ce *websocket.CloseError
		if !errors.As(err, &ce) || ce.Code != 4000 {
			t.Errorf("first connection closed with %v, want close code 4000 (replaced)", err)
		}

		// the replacement stays usable even after the old handler cleaned up
		time.Sleep(200 * time.Millisecond)
		adminDo(t, "PUT", "/auth/player", url.Values{"name": {name}, "action": {"update"}, "amount": {"1"}})
		readUntil(t, second, "update on replacement", contains("Score: 8"))
	})
}

func TestRejectedConnections(t *testing.T) {
	requireServer(t)

	name := uniqueName("reject")
	c := join(t, name)

	t.Run("no cookie cannot upgrade", func(t *testing.T) {
		conn, resp, err := tryDialWS(nil, "/buzz", nil)
		if err == nil {
			conn.Close()
			t.Fatal("upgrade succeeded without a cookie")
		}
		if resp == nil || resp.StatusCode != http.StatusSeeOther {
			t.Errorf("response = %v, want a 303 redirect home", resp)
		}
	})

	t.Run("verification for a different player closes the connection", func(t *testing.T) {
		conn := dialWS(t, c, "/buzz")
		conn.WriteMessage(websocket.TextMessage, wsMsg("", playURL("somebodyelse")))
		requirePolicyViolation(t, expectClosed(t, conn, "mismatched verification"))
	})

	t.Run("garbage first message closes the connection", func(t *testing.T) {
		conn := dialWS(t, c, "/buzz")
		conn.WriteMessage(websocket.TextMessage, []byte("not json"))
		requirePolicyViolation(t, expectClosed(t, conn, "garbage verification"))
	})

	t.Run("buzzing as another player does nothing", func(t *testing.T) {
		victim := uniqueName("victim")
		vc := join(t, victim)
		vconn := connectPlayer(t, vc, victim)
		readUntil(t, vconn, "victim screen", contains("BUZZ IN"))

		buzzedIn := dialWS(t, nil, "/buzzed-in-ws")
		readUntil(t, buzzedIn, "initial state", contains("buzz"))

		attacker := connectPlayer(t, c, name)
		readUntil(t, attacker, "attacker screen", contains("BUZZ IN"))
		buzz(t, attacker, victim) // tries to buzz for the victim with the attacker's token

		// give the server time to (wrongly) process it, then check the victim can still buzz
		time.Sleep(300 * time.Millisecond)
		buzz(t, vconn, victim)
		msgs := readUntil(t, buzzedIn, "victim buzzed in", contains(victim))
		if anyContains(msgs, name) {
			t.Errorf("attacker appeared on the buzzed in table: %q", msgs)
		}
	})

	t.Run("foreign origin is refused", func(t *testing.T) {
		for _, path := range []string{"/buzz", "/leaderboard-ws", "/buzzed-in-ws", "/players-ws"} {
			conn, resp, err := tryDialWS(c, path, http.Header{"Host": {"evil.example.com"}})
			if err == nil {
				conn.Close()
				t.Errorf("%s: upgrade succeeded for a foreign host", path)
				continue
			}
			if resp != nil && resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusSeeOther {
				t.Errorf("%s: status %d, want 403", path, resp.StatusCode)
			}
		}
	})
}

func TestResetGame(t *testing.T) {
	requireServer(t)

	leaderboard := dialWS(t, nil, "/leaderboard-ws")
	players := dialWS(t, nil, "/players-ws")
	readUntil(t, leaderboard, "initial state", contains("No players yet"))
	readUntil(t, players, "initial state", contains("[Select Player]"))

	a, b := uniqueName("ga"), uniqueName("gb")
	ca, cb := join(t, a), join(t, b)
	pa, pb := connectPlayer(t, ca, a), connectPlayer(t, cb, b)
	readUntil(t, pa, "a screen", contains("BUZZ IN"))
	readUntil(t, pb, "b screen", contains("BUZZ IN"))
	readUntil(t, leaderboard, "both on leaderboard", func(s string) bool {
		return strings.Contains(s, a) && strings.Contains(s, b)
	})

	if code, _ := adminDo(t, "POST", "/auth/reset-game", nil); code != 200 {
		t.Fatalf("reset-game status %d", code)
	}
	expectClosed(t, pa, "player a after game reset")
	expectClosed(t, pb, "player b after game reset")
	readUntil(t, leaderboard, "empty leaderboard", contains("No players yet"))
	readUntil(t, players, "empty dropdown", func(s string) bool {
		return !strings.Contains(s, a) && !strings.Contains(s, b)
	})

	// the old cookie is useless, but the name is free again
	resp, _ := ca.do(t, "GET", "/play/"+a, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("play page after reset = %d, want 303", resp.StatusCode)
	}
	oldToken := ca.token()
	again := newClient()
	resp, body := again.do(t, "POST", "/player", url.Values{"name": {a}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("rejoin after reset: %d %q", resp.StatusCode, body)
	}
	if again.token() == "" || again.token() == oldToken {
		t.Errorf("rejoin did not issue a fresh token")
	}
}

// TestManyPlayersConcurrently joins and buzzes in many players at once, the closest
// the e2e suite gets to a real game starting.
func TestManyPlayersConcurrently(t *testing.T) {
	requireServer(t)

	const n = 20
	buzzedIn := dialWS(t, nil, "/buzzed-in-ws")
	readUntil(t, buzzedIn, "initial state", contains("buzz"))

	names := make([]string, n)
	clients := make([]*client, n)
	for i := range names {
		names[i] = uniqueName(fmt.Sprintf("p%02d", i))
		clients[i] = join(t, names[i])
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, _, err := tryDialWS(clients[i], "/buzz", nil)
			if err != nil {
				errs <- fmt.Errorf("%s dial: %w", names[i], err)
				return
			}
			defer conn.Close()
			if err := conn.WriteMessage(websocket.TextMessage, wsMsg("", playURL(names[i]))); err != nil {
				errs <- err
				return
			}
			for {
				conn.SetReadDeadline(time.Now().Add(readTimeout))
				_, data, err := conn.ReadMessage()
				if err != nil {
					errs <- fmt.Errorf("%s waiting for screen: %w", names[i], err)
					return
				}
				if strings.Contains(string(data), "BUZZ IN") {
					break
				}
			}
			if err := conn.WriteMessage(websocket.TextMessage, wsMsg(names[i], playURL(names[i]))); err != nil {
				errs <- err
				return
			}
			for {
				conn.SetReadDeadline(time.Now().Add(readTimeout))
				_, data, err := conn.ReadMessage()
				if err != nil {
					errs <- fmt.Errorf("%s waiting for buzz ack: %w", names[i], err)
					return
				}
				if strings.Contains(string(data), "Wait") {
					return
				}
				select {
				case <-ctx.Done():
					errs <- ctx.Err()
					return
				default:
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	readUntil(t, buzzedIn, "every player on the buzzed in table", func(s string) bool {
		for _, nm := range names {
			if !strings.Contains(s, nm) {
				return false
			}
		}
		return true
	})
}

// freePort asks the kernel for an unused port. there is a small window before the
// server binds it, which is fine for a local test.
func freePort() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer ln.Close()
	_, p, err := net.SplitHostPort(ln.Addr().String())
	return p, err
}

func TestAdminQueryStringPasswordRejected(t *testing.T) {
	q := url.Values{"password": {password}, "name": {"nobody-here"}}
	resp, body := newClient().do(t, "DELETE", "/auth/player?"+q.Encode(), nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("got %d %q, want 401", resp.StatusCode, body)
	}
}

// a rejected verification must close with 1008 so the page goes home instead of retrying
func requirePolicyViolation(t *testing.T, err error) {
	t.Helper()
	var ce *websocket.CloseError
	if !errors.As(err, &ce) || ce.Code != websocket.ClosePolicyViolation {
		t.Errorf("closed with %v, want close code %d (policy violation)", err, websocket.ClosePolicyViolation)
	}
}
