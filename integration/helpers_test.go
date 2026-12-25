// Package integration runs the real router, middleware and websocket
// handlers in-process behind httptest and drives them like a browser would.
package integration

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"trivia-app/handlers"
	"trivia-app/handlers/ws_handlers"
	"trivia-app/server"
	"trivia-app/shared"

	"github.com/gorilla/websocket"
)

const password = "integration-password"

func TestMain(m *testing.M) {
	log.SetOutput(io.Discard) // the server logs every request
	// start the same background goroutines cmd/main.go starts
	handlers.InitQrCode()
	shared.Password = password
	go ws_handlers.BroadcastLeaderboard()
	go ws_handlers.BroadcastBuzzedIn()
	go ws_handlers.BroadcastPlayerList()
	go shared.PlayerStore.Start()
	os.Exit(m.Run())
}

// app is a running server plus helpers.
type app struct {
	t   *testing.T
	srv *httptest.Server
}

// newApp starts the full server (router and middleware) on a random port.
func newApp(t *testing.T) *app {
	t.Helper()
	resetGame(t)
	srv := httptest.NewServer(server.Server().Handler)
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
		resetGame(t)
	})
	return &app{t: t, srv: srv}
}

func resetGame(t *testing.T) {
	t.Helper()
	shared.PlayerStore.ResetGame()
	drain()
}

// drain empties the broadcast signal channels
func drain() {
	for _, ch := range []chan bool{shared.LeaderboardChan, shared.BuzzedInChan, shared.PlayerListChan} {
		for {
			select {
			case <-ch:
				continue
			default:
			}
			break
		}
	}
}

// client is an http client with its own cookie jar, i.e. one browser.
type client struct {
	a    *app
	http *http.Client
	jar  *cookiejar.Jar
}

func (a *app) newClient() *client {
	jar, _ := cookiejar.New(nil)
	return &client{
		a:   a,
		jar: jar,
		http: &http.Client{
			Jar:     jar,
			Timeout: 5 * time.Second,
			// inspect redirects instead of following them
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

type response struct {
	Code   int
	Header http.Header
	Body   string
}

func (c *client) do(method, path string, form url.Values, htmx bool) response {
	c.a.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, c.a.srv.URL+path, body)
	if err != nil {
		c.a.t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	res, err := c.http.Do(req)
	if err != nil {
		c.a.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	return response{Code: res.StatusCode, Header: res.Header, Body: string(data)}
}

func (c *client) get(path string) response { c.a.t.Helper(); return c.do("GET", path, nil, false) }

func (c *client) post(path string, form url.Values) response {
	c.a.t.Helper()
	return c.do("POST", path, form, false)
}

// join creates a player through the real endpoint and returns the response
func (c *client) join(name string) response {
	c.a.t.Helper()
	return c.do("POST", "/player", url.Values{"name": {name}}, true)
}

func (c *client) mustJoin(name string) {
	c.a.t.Helper()
	res := c.join(name)
	if res.Header.Get("HX-Location") != "/play/"+url.PathEscape(name) {
		c.a.t.Fatalf("join %q failed: %d %q (HX-Location %q)", name, res.Code, res.Body, res.Header.Get("HX-Location"))
	}
}

func (c *client) cookies() []*http.Cookie {
	u, _ := url.Parse(c.a.srv.URL)
	return c.jar.Cookies(u)
}

// admin calls an /auth endpoint with the right password
func (a *app) admin(method, path string, form url.Values) response {
	a.t.Helper()
	if form == nil {
		form = url.Values{}
	}
	form.Set("password", password)
	if method == http.MethodDelete || method == http.MethodGet {
		// net/http does not parse request bodies for DELETE, and htmx sends
		// DELETE parameters in the query string as well
		return a.newClient().do(method, path+"?"+form.Encode(), nil, false)
	}
	return a.newClient().do(method, path, form, false)
}

// wsConn wraps a websocket client connection. Reads run in a background pump
// started on the first read, because a gorilla read that times out leaves the
// connection unusable and tests need to poll with timeouts. Set ping handlers
// before the first read.
type wsConn struct {
	t    *testing.T
	conn *websocket.Conn

	once sync.Once
	msgs chan string
	mu   sync.Mutex
	err  error
}

func (a *app) wsURL(path string) string { return "ws" + strings.TrimPrefix(a.srv.URL, "http") + path }

// dial opens a websocket. The server only accepts Host localhost:8080 or 127.0.0.1:8080
// (the origin check in shared/data.go), so the Host header is overridden.
func (a *app) dialWith(path string, cookies []*http.Cookie, host string) (*wsConn, *http.Response, error) {
	h := http.Header{}
	h.Set("Host", host)
	for _, c := range cookies {
		h.Add("Cookie", c.Name+"="+c.Value)
	}
	conn, res, err := websocket.DefaultDialer.Dial(a.wsURL(path), h)
	if err != nil {
		return nil, res, err
	}
	w := &wsConn{t: a.t, conn: conn}
	a.t.Cleanup(func() { conn.Close() })
	return w, res, nil
}

func (a *app) dial(path string, cookies []*http.Cookie) *wsConn {
	a.t.Helper()
	w, res, err := a.dialWith(path, cookies, "localhost:8080")
	if err != nil {
		code := 0
		if res != nil {
			code = res.StatusCode
		}
		a.t.Fatalf("dial %s: %v (status %d)", path, err, code)
	}
	return w
}

// observer opens one of the read-only broadcast sockets and consumes the initial state.
func (a *app) observer(path string) (*wsConn, string) {
	a.t.Helper()
	w := a.dial(path, nil)
	return w, w.read(2 * time.Second)
}

func (w *wsConn) pump() {
	w.once.Do(func() {
		w.msgs = make(chan string, 1024)
		go func() {
			defer close(w.msgs)
			for {
				_, data, err := w.conn.ReadMessage()
				if err != nil {
					w.mu.Lock()
					w.err = err
					w.mu.Unlock()
					return
				}
				w.msgs <- string(data)
			}
		}()
	})
}

func (w *wsConn) read(timeout time.Duration) string {
	w.t.Helper()
	msg, err := w.tryRead(timeout)
	if err != nil {
		w.t.Fatalf("read: %v", err)
	}
	return msg
}

var errReadTimeout = errors.New("timeout waiting for a message")

// tryRead returns the next message, errReadTimeout if none arrives in time, or
// the connection's error once it has ended.
func (w *wsConn) tryRead(timeout time.Duration) (string, error) {
	w.pump()
	select {
	case msg, ok := <-w.msgs:
		if !ok {
			w.mu.Lock()
			defer w.mu.Unlock()
			return "", w.err
		}
		return msg, nil
	case <-time.After(timeout):
		return "", errReadTimeout
	}
}

// readUntil keeps reading until pred is satisfied and returns that message.
func (w *wsConn) readUntil(what string, timeout time.Duration, pred func(string) bool) string {
	w.t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		msg, err := w.tryRead(time.Until(deadline))
		if err != nil {
			w.t.Fatalf("waiting for %s: %v (last message: %q)", what, err, last)
		}
		if pred(msg) {
			return msg
		}
		last = msg
	}
	w.t.Fatalf("timed out waiting for %s (last message: %q)", what, last)
	return ""
}

func (w *wsConn) expectNothing(d time.Duration) {
	w.t.Helper()
	if msg, err := w.tryRead(d); err == nil {
		w.t.Fatalf("unexpected message: %q", msg)
	}
}

// expectClosed waits for the connection to end and returns the close error, or
// nil if it was dropped without a close frame.
func (w *wsConn) expectClosed(timeout time.Duration) *websocket.CloseError {
	w.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		_, err := w.tryRead(time.Until(deadline))
		if err == nil {
			continue
		}
		if err == errReadTimeout {
			w.t.Fatal("connection was not closed")
		}
		var ce *websocket.CloseError
		if errors.As(err, &ce) {
			return ce
		}
		return nil
	}
}

func (w *wsConn) send(name, currentURL string) {
	w.t.Helper()
	msg := map[string]any{"name": name, "HEADERS": map[string]string{"HX-Current-URL": currentURL}}
	data, _ := json.Marshal(msg)
	if err := w.conn.WriteMessage(websocket.TextMessage, data); err != nil {
		w.t.Fatalf("send: %v", err)
	}
}

// player is a joined browser with a verified /buzz websocket.
type player struct {
	name   string
	client *client
	ws     *wsConn
	url    string
}

func (a *app) joinedPlayer(name string) *player {
	a.t.Helper()
	c := a.newClient()
	c.mustJoin(name)
	return &player{name: name, client: c, url: a.srv.URL + "/play/" + url.PathEscape(name)}
}

// connect opens the /buzz socket, sends the verification message, and returns the first screen.
func (p *player) connect() string {
	p.client.a.t.Helper()
	p.ws = p.client.a.dial("/buzz", p.client.cookies())
	p.ws.send("", p.url)
	return p.ws.read(2 * time.Second)
}

func (p *player) buzz() { p.client.a.t.Helper(); p.ws.send(p.name, p.url) }

// connectedPlayer joins and connects.
func (a *app) connectedPlayer(name string) *player {
	a.t.Helper()
	p := a.joinedPlayer(name)
	p.connect()
	return p
}

func countIn(s, sub string) int { return strings.Count(s, sub) }

func has(sub string) func(string) bool {
	return func(s string) bool { return strings.Contains(s, sub) }
}

func hasNot(sub string) func(string) bool {
	return func(s string) bool { return !strings.Contains(s, sub) }
}

func all(preds ...func(string) bool) func(string) bool {
	return func(s string) bool {
		for _, p := range preds {
			if !p(s) {
				return false
			}
		}
		return true
	}
}

// waitFor polls cond.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func scoreOf(t *testing.T, name string) int {
	t.Helper()
	tok, ok := shared.PlayerStore.NameToToken(name)
	if !ok {
		t.Fatalf("no player %q", name)
	}
	p, _ := shared.PlayerStore.GetPlayer(tok)
	return p.Score
}

func indexOf(s, sub string) int { return strings.Index(s, sub) }
