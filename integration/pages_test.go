package integration

import (
	"net/url"
	"strings"
	"testing"
	"trivia-app/shared"
)

func TestPagesRender(t *testing.T) {
	a := newApp(t)
	c := a.newClient()

	tests := []struct {
		path string
		want string // text the page must contain
	}{
		{"/", "<html"},
		{"/pages", "Leaderboard"},
		{"/join", "<html"},
		{"/leaderboard", "leaderboard-ws"},
		{"/buzzed-in", "buzzed-in-ws"},
		{"/game", "leaderboard-ws"},
		{"/admin", "<html"},
		{"/health", "OK"},
		{"/public/htmx.js", "htmx"},
		{"/public/play-ws.js", "htmx:wsClose"},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			res := c.get(tt.path)
			if res.Code != 200 {
				t.Fatalf("status = %d, body %q", res.Code, res.Body)
			}
			if !strings.Contains(res.Body, tt.want) {
				t.Errorf("body does not contain %q", tt.want)
			}
		})
	}
}

func TestLayoutNoLongerLoadsPingPongScript(t *testing.T) {
	a := newApp(t)
	res := a.newClient().get("/")
	if strings.Contains(res.Body, "ping-pong.js") {
		t.Error("layout still references the deleted ping-pong.js")
	}
	if got := a.newClient().get("/public/ping-pong.js"); got.Code == 200 {
		t.Error("ping-pong.js is still served")
	}
}

func TestQRCodeServedAsPNG(t *testing.T) {
	a := newApp(t)
	res := a.newClient().get("/public/qrcode.png")
	if res.Code != 200 || !strings.HasPrefix(res.Body, "\x89PNG") {
		t.Errorf("status %d, body starts %q", res.Code, res.Body[:min(8, len(res.Body))])
	}
}

func TestUnknownPathRedirectsHome(t *testing.T) {
	a := newApp(t)
	res := a.newClient().get("/no/such/page")
	if res.Code != 303 || res.Header.Get("Location") != "/" {
		t.Errorf("status %d, Location %q, want 303 to /", res.Code, res.Header.Get("Location"))
	}
}

func TestHomeGreetsReturningPlayer(t *testing.T) {
	a := newApp(t)
	c := a.newClient()
	if strings.Contains(c.get("/").Body, "Zelda") {
		t.Fatal("name shown before joining")
	}
	c.mustJoin("Zelda")
	if !strings.Contains(c.get("/").Body, "Zelda") {
		t.Error("home page does not show the returning player's name")
	}
}

func TestAdminListsPlayers(t *testing.T) {
	a := newApp(t)
	a.joinedPlayer("Link")
	a.joinedPlayer("Zelda")
	body := a.newClient().get("/admin").Body
	for _, n := range []string{"Link", "Zelda"} {
		if !strings.Contains(body, n) {
			t.Errorf("admin page missing player %q", n)
		}
	}
}

func TestJoinFlow(t *testing.T) {
	a := newApp(t)
	c := a.newClient()

	t.Run("new player gets a cookie and a redirect", func(t *testing.T) {
		res := c.join("Alice")
		if res.Header.Get("HX-Location") != "/play/Alice" {
			t.Errorf("HX-Location = %q", res.Header.Get("HX-Location"))
		}
		if len(c.cookies()) != 1 || c.cookies()[0].Name != "trivia-app-token" {
			t.Errorf("cookies = %v", c.cookies())
		}
	})
	t.Run("non-htmx join is a 303", func(t *testing.T) {
		c2 := a.newClient()
		res := c2.do("POST", "/player", url.Values{"name": {"Bob"}}, false)
		if res.Code != 303 || res.Header.Get("Location") != "/play/Bob" {
			t.Errorf("status %d Location %q", res.Code, res.Header.Get("Location"))
		}
	})
	t.Run("names are escaped in the redirect", func(t *testing.T) {
		c2 := a.newClient()
		res := c2.join("Mary Ann")
		if res.Header.Get("HX-Location") != "/play/Mary%20Ann" {
			t.Errorf("HX-Location = %q", res.Header.Get("HX-Location"))
		}
		if page := c2.get("/play/Mary%20Ann"); page.Code != 200 || !strings.Contains(page.Body, "Mary Ann") {
			t.Errorf("play page for a name with a space: %d", page.Code)
		}
	})
	t.Run("surrounding whitespace is trimmed", func(t *testing.T) {
		c2 := a.newClient()
		res := c2.join("  Carol  ")
		if res.Header.Get("HX-Location") != "/play/Carol" {
			t.Errorf("HX-Location = %q", res.Header.Get("HX-Location"))
		}
	})
	t.Run("duplicate name is rejected", func(t *testing.T) {
		res := a.newClient().join("alice")
		if !strings.Contains(res.Body, "already exists") {
			t.Errorf("body = %q", res.Body)
		}
		if res.Header.Get("HX-Location") != "" {
			t.Error("duplicate join redirected")
		}
	})
	t.Run("invalid name is rejected", func(t *testing.T) {
		for _, n := range []string{"", "   ", "bad#name", "emoji😀", "a<b", "a/b", "a+b", "a.b", "<b>x</b>"} {
			c2 := a.newClient()
			res := c2.join(n)
			if !strings.Contains(res.Body, "name can only contain") {
				t.Errorf("join(%q) body = %q", n, res.Body)
			}
			if len(c2.cookies()) != 0 {
				t.Errorf("join(%q) set a cookie", n)
			}
		}
	})
	t.Run("the same browser rejoining recovers its session", func(t *testing.T) {
		before := len(a.playerNames())
		res := c.join("Alice")
		if res.Header.Get("HX-Location") != "/play/Alice" {
			t.Errorf("HX-Location = %q", res.Header.Get("HX-Location"))
		}
		if after := len(a.playerNames()); after != before {
			t.Errorf("rejoin created a new player (%d -> %d)", before, after)
		}
	})
	t.Run("rejoining with a different spelling lands on the stored name", func(t *testing.T) {
		before := len(a.playerNames())
		for _, typed := range []string{"ALICE", "alice", "aLiCe", "  alice  "} {
			res := c.join(typed)
			if got := res.Header.Get("HX-Location"); got != "/play/Alice" {
				t.Fatalf("join(%q): HX-Location = %q, want /play/Alice", typed, got)
			}
			// the page they are sent to must load instead of bouncing home
			page := c.get("/play/Alice")
			if page.Code != 200 || !strings.Contains(page.Body, "Hi Alice!") {
				t.Fatalf("join(%q): /play/Alice gave %d %q", typed, page.Code, page.Body)
			}
		}
		if after := len(a.playerNames()); after != before {
			t.Errorf("rejoin created a new player (%d -> %d)", before, after)
		}
	})
	t.Run("a browser that already has a player can add a second one", func(t *testing.T) {
		// c owns "Alice". Joining "Dave" from the same browser creates a second player
		res := c.join("Dave")
		if res.Header.Get("HX-Location") != "/play/Dave" {
			t.Errorf("HX-Location = %q, body %q", res.Header.Get("HX-Location"), res.Body)
		}
	})
}

func (a *app) playerNames() []string {
	var names []string
	for _, p := range shared.PlayerStore.AllPlayers() {
		names = append(names, p.Name)
	}
	return names
}

func TestGetPlayerEndpoint(t *testing.T) {
	a := newApp(t)
	c := a.newClient()

	if res := c.get("/player?name=Eve"); res.Code != 400 || res.Body != "missing cookie" {
		t.Errorf("without cookie: %d %q", res.Code, res.Body)
	}
	c.mustJoin("Eve")
	if res := c.get("/player?name=Eve"); res.Code != 200 || res.Body != "OK" {
		t.Errorf("own name: %d %q", res.Code, res.Body)
	}
	if res := c.get("/player?name=Someone"); res.Code != 400 {
		t.Errorf("someone else's name: %d", res.Code)
	}
	if res := c.get("/player"); res.Code != 400 {
		t.Errorf("no name: %d", res.Code)
	}
}

func TestPlayPageAccess(t *testing.T) {
	a := newApp(t)
	owner := a.newClient()
	owner.mustJoin("Frank")

	t.Run("owner sees the page", func(t *testing.T) {
		res := owner.get("/play/Frank")
		if res.Code != 200 || !strings.Contains(res.Body, "Hi Frank!") {
			t.Errorf("%d %q", res.Code, res.Body)
		}
		if !strings.Contains(res.Body, `ws-connect="/buzz"`) {
			t.Error("play page has no websocket connection")
		}
	})
	t.Run("stranger is sent home", func(t *testing.T) {
		res := a.newClient().get("/play/Frank")
		if res.Code != 303 || res.Header.Get("Location") != "/" {
			t.Errorf("%d Location %q", res.Code, res.Header.Get("Location"))
		}
	})
	t.Run("owner cannot open another player's page", func(t *testing.T) {
		other := a.newClient()
		other.mustJoin("Grace")
		res := other.get("/play/Frank")
		if res.Code != 303 {
			t.Errorf("status = %d, want a redirect", res.Code)
		}
	})
	t.Run("page name is case sensitive", func(t *testing.T) {
		if res := owner.get("/play/frank"); res.Code != 303 {
			t.Errorf("status = %d, want a redirect", res.Code)
		}
	})
}

// htmx sends DELETE params in the URL by default; the layout must switch that
// off so the admin password in a DELETE travels in the body.
func TestLayoutHtmxSendsDeleteParamsInBody(t *testing.T) {
	a := newApp(t)
	res := a.newClient().get("/")
	var cfg string
	for _, line := range strings.Split(res.Body, "\n") {
		if strings.Contains(line, `name="htmx-config"`) {
			cfg = line
		}
	}
	if cfg == "" {
		t.Fatal("layout has no htmx-config meta tag")
	}
	if !strings.Contains(cfg, `methodsThatUseUrlParams":["get"]`) {
		t.Errorf("htmx-config = %q, want only get in methodsThatUseUrlParams", cfg)
	}
}

func TestAdminQueryStringPasswordRejected(t *testing.T) {
	a := newApp(t)
	a.newClient().mustJoin("Qwen")
	res := a.newClient().do("DELETE", "/auth/player?password="+password+"&name=Qwen", nil, false)
	if res.Code != 401 {
		t.Fatalf("status = %d, body %q, want 401", res.Code, res.Body)
	}
}

func TestJoinRejectsTooLongNameAndShowsLimit(t *testing.T) {
	a := newApp(t)
	res := a.newClient().join(strings.Repeat("a", 31))
	if res.Header.Get("HX-Location") != "" {
		t.Fatalf("a 31 character name was accepted")
	}
	if !strings.Contains(res.Body, "max 30 characters") {
		t.Errorf("body %q does not state the character limit", res.Body)
	}
	if res := a.newClient().join(strings.Repeat("a", 15) + " " + strings.Repeat("b", 14)); res.Header.Get("HX-Location") == "" {
		t.Errorf("a 30 character name was rejected: %q", res.Body)
	}
}

func TestJoinCookieIsHttpOnlyAndSameSite(t *testing.T) {
	a := newApp(t)
	// the client's cookie jar drops attributes, so read the raw Set-Cookie header
	res := a.newClient().join("Cookie Monster")
	sc := res.Header.Get("Set-Cookie")
	for _, want := range []string{"HttpOnly", "SameSite=Lax", "Path=/"} {
		if !strings.Contains(sc, want) {
			t.Errorf("Set-Cookie %q does not contain %q", sc, want)
		}
	}
	if strings.Contains(sc, "Secure") {
		t.Errorf("Set-Cookie %q is Secure over plain http", sc)
	}
}

func TestHomeNameInputHasMaxlength(t *testing.T) {
	res := newApp(t).newClient().get("/")
	if !strings.Contains(res.Body, `maxlength="30"`) {
		t.Error("name input has no maxlength")
	}
}
