package middleware

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"trivia-app/shared"
	"trivia-app/util"
)

func TestMain(m *testing.M) {
	go shared.PlayerStore.Start()
	os.Exit(m.Run())
}

// okHandler records whether it was called and what context it saw.
type okHandler struct {
	mu     sync.Mutex
	called bool
	req    *http.Request
}

func (h *okHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.called = true
	h.req = r
	h.mu.Unlock()
	w.WriteHeader(http.StatusTeapot)
	w.Write([]byte("reached"))
}

func setPassword(t *testing.T, pw string) {
	t.Helper()
	old := shared.Password
	shared.Password = pw
	t.Cleanup(func() { shared.Password = old })
}

func TestAuth_NonAuthPathsPassThrough(t *testing.T) {
	setPassword(t, "secret")
	for _, path := range []string{"/", "/play/bob", "/player", "/leaderboard", "/public/htmx.js", "/authors", "/x/auth/y"} {
		t.Run(path, func(t *testing.T) {
			h := &okHandler{}
			rec := httptest.NewRecorder()
			Auth(h).ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
			// "/authors" starts with "/auth" so it is protected. everything else must pass through
			if path == "/authors" {
				if h.called {
					t.Errorf("%s reached the handler without a password", path)
				}
				return
			}
			if !h.called {
				t.Errorf("%s did not reach the handler", path)
			}
		})
	}
}

func TestAuth_Rejections(t *testing.T) {
	setPassword(t, "secret")

	tests := []struct {
		name     string
		htmx     bool
		target   string
		wantCode int
		wantBody string
	}{
		{"no password", false, "/auth/reset-game", 401, "password is required"},
		{"empty password", false, "/auth/reset-game?password=", 401, "password is required"},
		{"whitespace password", false, "/auth/reset-game?password=%20%20", 401, "password is required"},
		{"wrong password", false, "/auth/reset-game?password=nope", 401, "incorrect password"},
		{"wrong case", false, "/auth/reset-game?password=SECRET", 401, "incorrect password"},
		{"prefix of password", false, "/auth/reset-game?password=secre", 401, "incorrect password"},
		{"password with suffix", false, "/auth/reset-game?password=secrets", 401, "incorrect password"},
		// htmx requests get a 200 carrying an error fragment that htmx swaps into the page
		{"htmx no password", true, "/auth/reset-game", 200, "password is required"},
		{"htmx wrong password", true, "/auth/reset-game?password=nope", 200, "incorrect password"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &okHandler{}
			rec := httptest.NewRecorder()
			// "?password=x" in a target means "send password=x in the body"
			path, pw, hasPW := strings.Cut(tt.target, "?password=")
			var r *http.Request
			if hasPW {
				r = httptest.NewRequest("POST", path, strings.NewReader("password="+pw))
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			} else {
				r = httptest.NewRequest("POST", path, nil)
			}
			if tt.htmx {
				r.Header.Set("HX-Request", "true")
			}
			Auth(h).ServeHTTP(rec, r)

			if h.called {
				t.Fatal("handler was reached despite failed auth")
			}
			if rec.Code != tt.wantCode {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantCode)
			}
			if !strings.Contains(rec.Body.String(), tt.wantBody) {
				t.Errorf("body = %q, want it to contain %q", rec.Body.String(), tt.wantBody)
			}
		})
	}
}

func TestAuth_QueryStringPasswordRejected(t *testing.T) {
	setPassword(t, "secret")
	for _, m := range []string{"GET", "POST", "PUT", "DELETE"} {
		h := &okHandler{}
		rec := httptest.NewRecorder()
		Auth(h).ServeHTTP(rec, httptest.NewRequest(m, "/auth/player?password=secret", nil))
		if h.called || rec.Code != 401 || !strings.Contains(rec.Body.String(), "password is required") {
			t.Errorf("%s: called=%v code=%d body=%q, want 401 password is required", m, h.called, rec.Code, rec.Body.String())
		}
	}
}

func TestAuth_Success(t *testing.T) {
	setPassword(t, "secret")

	t.Run("form body", func(t *testing.T) {
		h := &okHandler{}
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/auth/reset-game", strings.NewReader(url.Values{"password": {"secret"}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		Auth(h).ServeHTTP(rec, r)
		if !h.called {
			t.Error("correct password in the form body was rejected")
		}
	})
	t.Run("password in a DELETE body", func(t *testing.T) {
		h := &okHandler{}
		r := httptest.NewRequest("DELETE", "/auth/player", strings.NewReader(url.Values{"password": {"secret"}, "name": {"bob"}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		Auth(h).ServeHTTP(httptest.NewRecorder(), r)
		if !h.called {
			t.Fatal("correct password in a DELETE body was rejected")
		}
		if got := util.ReadValue(h.req, "name"); got != "bob" {
			t.Errorf("handler read name = %q, want bob", got)
		}
	})
	t.Run("wrong password in a DELETE body", func(t *testing.T) {
		h := &okHandler{}
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("DELETE", "/auth/player", strings.NewReader(url.Values{"password": {"nope"}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		Auth(h).ServeHTTP(rec, r)
		if h.called || rec.Code != 401 {
			t.Errorf("called=%v code=%d, want rejected with 401", h.called, rec.Code)
		}
	})
	t.Run("surrounding whitespace is trimmed", func(t *testing.T) {
		h := &okHandler{}
		r := httptest.NewRequest("POST", "/auth/x", strings.NewReader("password=%20secret%20"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		Auth(h).ServeHTTP(httptest.NewRecorder(), r)
		if !h.called {
			t.Error("password with surrounding whitespace was rejected")
		}
	})
	t.Run("every verb", func(t *testing.T) {
		// GET is excluded: bodies are not read for it, and no /auth route uses GET
		for _, m := range []string{"POST", "PUT", "DELETE"} {
			h := &okHandler{}
			r := httptest.NewRequest(m, "/auth/player", strings.NewReader("password=secret"))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			Auth(h).ServeHTTP(httptest.NewRecorder(), r)
			if !h.called {
				t.Errorf("%s with the right password was rejected", m)
			}
		}
	})
	t.Run("form values stay available to the handler", func(t *testing.T) {
		h := &okHandler{}
		r := httptest.NewRequest("PUT", "/auth/player", strings.NewReader(url.Values{
			"password": {"secret"}, "name": {"bob"}, "amount": {"5"},
		}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		Auth(h).ServeHTTP(httptest.NewRecorder(), r)
		if got := util.ReadValue(h.req, "name"); got != "bob" {
			t.Errorf("handler read name = %q, want bob", got)
		}
	})
}

func TestUserInfo_NoCookie(t *testing.T) {
	h := &okHandler{}
	UserInfo(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if !h.called {
		t.Fatal("request without a cookie must still reach the handler")
	}
	if h.req.Context().Value("player") != nil || h.req.Context().Value("token") != nil {
		t.Error("context carries a player without a cookie")
	}
}

func TestUserInfo_UnknownToken(t *testing.T) {
	h := &okHandler{}
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: util.COOKIE_NAME, Value: "not-a-real-token"})
	UserInfo(h).ServeHTTP(httptest.NewRecorder(), r)
	if !h.called {
		t.Fatal("request with a stale cookie must still reach the handler")
	}
	if h.req.Context().Value("player") != nil {
		t.Error("context carries a player for an unknown token")
	}
}

func TestUserInfo_KnownToken(t *testing.T) {
	shared.PlayerStore.ResetGame()
	t.Cleanup(shared.PlayerStore.ResetGame)
	token, err := shared.PlayerStore.InsertPlayer("Alice")
	if err != nil {
		t.Fatal(err)
	}

	h := &okHandler{}
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: util.COOKIE_NAME, Value: token})
	UserInfo(h).ServeHTTP(httptest.NewRecorder(), r)

	ctx := h.req.Context()
	if got, _ := ctx.Value("token").(string); got != token {
		t.Errorf("context token = %q, want %q", got, token)
	}
	player, ok := ctx.Value("player").(*shared.Player)
	if !ok || player == nil {
		t.Fatal("context has no *shared.Player")
	}
	if player.Name != "Alice" {
		t.Errorf("player name = %q", player.Name)
	}
}

func TestUserInfo_TokenFromDeletedPlayer(t *testing.T) {
	shared.PlayerStore.ResetGame()
	t.Cleanup(shared.PlayerStore.ResetGame)
	token, _ := shared.PlayerStore.InsertPlayer("Alice")
	shared.PlayerStore.DeletePlayer(token)

	h := &okHandler{}
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: util.COOKIE_NAME, Value: token})
	UserInfo(h).ServeHTTP(httptest.NewRecorder(), r)
	if h.req.Context().Value("player") != nil {
		t.Error("a removed player's cookie still authenticates")
	}
}

func TestCreateStack_Order(t *testing.T) {
	var order []string
	mk := func(name string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, name+" in")
				next.ServeHTTP(w, r)
				order = append(order, name+" out")
			})
		}
	}
	final := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { order = append(order, "handler") })

	CreateStack(mk("a"), mk("b"), mk("c"))(final).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))

	want := "a in,b in,c in,handler,c out,b out,a out"
	if got := strings.Join(order, ","); got != want {
		t.Errorf("order = %s\nwant    %s", got, want)
	}
}

func TestCreateStack_Empty(t *testing.T) {
	h := &okHandler{}
	CreateStack()(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if !h.called {
		t.Error("empty stack did not call the handler")
	}
}

func TestStack_AuthRunsBeforeUserInfo(t *testing.T) {
	// an unauthenticated /auth request must be rejected before any player lookup
	setPassword(t, "secret")
	h := &okHandler{}
	rec := httptest.NewRecorder()
	Stack()(h).ServeHTTP(rec, httptest.NewRequest("POST", "/auth/reset-game", nil))
	if h.called || rec.Code != http.StatusUnauthorized {
		t.Errorf("called=%v code=%d, want rejected with 401", h.called, rec.Code)
	}
}

func TestStack_ProtectedRouteReachesHandlerWithPlayer(t *testing.T) {
	setPassword(t, "secret")
	shared.PlayerStore.ResetGame()
	t.Cleanup(shared.PlayerStore.ResetGame)
	token, _ := shared.PlayerStore.InsertPlayer("Bob")

	h := &okHandler{}
	r := httptest.NewRequest("POST", "/auth/player", strings.NewReader("password=secret"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(&http.Cookie{Name: util.COOKIE_NAME, Value: token})
	Stack()(h).ServeHTTP(httptest.NewRecorder(), r)
	if !h.called {
		t.Fatal("handler not reached")
	}
	if p, ok := h.req.Context().Value("player").(*shared.Player); !ok || p.Name != "Bob" {
		t.Errorf("player in context = %v", h.req.Context().Value("player"))
	}
}

func TestLogger_PassesThroughAndPreservesResponse(t *testing.T) {
	h := &okHandler{}
	rec := httptest.NewRecorder()
	Logger(h).ServeHTTP(rec, httptest.NewRequest("GET", "/public/x.js", nil))
	if !h.called || rec.Code != http.StatusTeapot || rec.Body.String() != "reached" {
		t.Errorf("called=%v code=%d body=%q", h.called, rec.Code, rec.Body.String())
	}
}

func TestLogger_RedactsPasswordInURL(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	Logger(&okHandler{}).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("DELETE", "/auth/player?name=bob&password=hunter2", nil))
	out := buf.String()
	if strings.Contains(out, "hunter2") {
		t.Errorf("log leaks the password: %q", out)
	}
	if !strings.Contains(out, "name=bob") {
		t.Errorf("log lost the other params: %q", out)
	}
}
