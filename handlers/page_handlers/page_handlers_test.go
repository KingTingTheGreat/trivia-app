package page_handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"trivia-app/handlers"
	"trivia-app/handlers/ws_handlers"
	"trivia-app/shared"
)

func TestMain(m *testing.M) {
	go shared.PlayerStore.Start()
	os.Exit(m.Run())
}

func resetStore(t *testing.T) {
	t.Helper()
	shared.PlayerStore.ResetGame()
	t.Cleanup(shared.PlayerStore.ResetGame)
}

func addPlayer(t *testing.T, name string) string {
	t.Helper()
	tok, err := shared.PlayerStore.InsertPlayer(name)
	if err != nil {
		t.Fatalf("InsertPlayer(%q): %v", name, err)
	}
	return tok
}

// reqWithPlayer mimics middleware.UserInfo for the player behind token
func reqWithPlayer(t *testing.T, method, target, token string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(method, target, nil)
	p, ok := shared.PlayerStore.GetPlayer(token)
	if !ok {
		t.Fatalf("no player for token %q", token)
	}
	ctx := context.WithValue(r.Context(), "token", token)
	ctx = context.WithValue(ctx, "player", &p)
	return r.WithContext(ctx)
}

func serve(h http.HandlerFunc, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

// assertPage checks for a 200 response that rendered the whole layout and contains every snippet
func assertPage(t *testing.T, w *httptest.ResponseRecorder, contains ...string) string {
	t.Helper()
	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", w.Code, body)
	}
	if !strings.HasPrefix(strings.TrimSpace(body), "<!doctype html>") {
		t.Errorf("page does not start with the layout doctype")
	}
	if !strings.HasSuffix(strings.TrimSpace(body), "</html>") {
		t.Errorf("page was cut short (template error?); tail: %q", body[max(0, len(body)-200):])
	}
	for _, c := range contains {
		if !strings.Contains(body, c) {
			t.Errorf("page missing %q", c)
		}
	}
	return body
}

// ---------------------------------------------------------------- Home

func TestHome_Anonymous(t *testing.T) {
	w := serve(Home, httptest.NewRequest("GET", "/", nil))
	body := assertPage(t, w, "Enter your name:", `hx-post="/player"`)
	if !strings.Contains(body, `value=""`) {
		t.Errorf("name input should be empty for a visitor without a player")
	}
}

func TestHome_PrefillsNameOfExistingPlayer(t *testing.T) {
	resetStore(t)
	tok := addPlayer(t, "alice")
	w := serve(Home, reqWithPlayer(t, "GET", "/", tok))
	assertPage(t, w, `value="alice"`)
}

func TestHome_OtherPathsRedirectToRoot(t *testing.T) {
	for _, path := range []string{"/foo", "/play", "/join/", "/a/b/c"} {
		w := serve(Home, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusSeeOther {
			t.Errorf("%s: status = %d, want 303", path, w.Code)
		}
		if loc := w.Header().Get("Location"); loc != "/" {
			t.Errorf("%s: Location = %q, want /", path, loc)
		}
	}
}

// ---------------------------------------------------------------- Play

func playReq(t *testing.T, name string, withPlayer bool, token string) *http.Request {
	t.Helper()
	var r *http.Request
	if withPlayer {
		r = reqWithPlayer(t, "GET", "/play/"+url.PathEscape(name), token)
	} else {
		r = httptest.NewRequest("GET", "/play/"+url.PathEscape(name), nil)
	}
	r.SetPathValue("name", name)
	return r
}

func assertRedirectHome(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Errorf("status %d Location %q, want 303 to /", w.Code, w.Header().Get("Location"))
	}
}

func assertRedirectTo(t *testing.T, w *httptest.ResponseRecorder, want string) {
	t.Helper()
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != want {
		t.Errorf("status %d Location %q, want 303 to %s", w.Code, w.Header().Get("Location"), want)
	}
}

func TestPlay_RedirectsWithoutPlayer(t *testing.T) {
	resetStore(t)
	assertRedirectHome(t, serve(Play, playReq(t, "alice", false, "")))
}

func TestPlay_RedirectsOnNameMismatch(t *testing.T) {
	resetStore(t)
	tok := addPlayer(t, "alice")
	addPlayer(t, "bob")
	// alice's token must not open bob's buzzer page; it is sent to its own
	assertRedirectTo(t, serve(Play, playReq(t, "bob", true, tok)), "/play/alice")
	// a different spelling of the player's own name is sent to the stored spelling
	assertRedirectTo(t, serve(Play, playReq(t, "ALICE", true, tok)), "/play/alice")
}

func TestPlay_HTMXRedirectUsesHeader(t *testing.T) {
	resetStore(t)
	r := playReq(t, "alice", false, "")
	r.Header.Set("Hx-Request", "true")
	w := serve(Play, r)
	if w.Code != http.StatusOK || w.Header().Get("HX-Location") != "/" {
		t.Errorf("status %d HX-Location %q", w.Code, w.Header().Get("HX-Location"))
	}
}

func TestPlay_RendersWebsocketPage(t *testing.T) {
	resetStore(t)
	tok := addPlayer(t, "alice")
	body := assertPage(t, serve(Play, playReq(t, "alice", true, tok)),
		"Hi alice!", `ws-connect="/buzz"`, `id="player-data"`)
	if strings.Contains(body, `hx-post="/buzz`) {
		t.Errorf("play page must not use a REST buzz endpoint")
	}
}

// ---------------------------------------------------------------- Join

func TestJoin(t *testing.T) {
	t.Setenv("IP", "127.0.0.1")
	oldObj, oldErr := handlers.QrCodeObj, handlers.QrCodeErr
	t.Cleanup(func() { handlers.QrCodeObj, handlers.QrCodeErr = oldObj, oldErr })
	handlers.InitQrCode()
	if handlers.QrCodeErr != nil {
		t.Fatalf("InitQrCode: %v", handlers.QrCodeErr)
	}

	assertPage(t, serve(Join, httptest.NewRequest("GET", "/join", nil)),
		"Scan the QR code to join the game",
		`src="/public/qrcode.png"`,
		`href="http://127.0.0.1:8080"`,
	)
}

// ---------------------------------------------------------------- Leaderboard, BuzzedIn, Game

func TestLeaderboardPage(t *testing.T) {
	assertPage(t, serve(Leaderboard, httptest.NewRequest("GET", "/leaderboard", nil)),
		"Leaderboard", "Top players by score", `ws-connect="/leaderboard-ws"`, `id="leaderboard-table"`)
}

func TestBuzzedInPage(t *testing.T) {
	assertPage(t, serve(BuzzedIn, httptest.NewRequest("GET", "/buzzed-in", nil)),
		"Buzzed In", "Players ranked by reaction speed", `ws-connect="/buzzed-in-ws"`, `id="buzzed-in-table"`)
}

func TestGamePage(t *testing.T) {
	body := assertPage(t, serve(Game, httptest.NewRequest("GET", "/game", nil)),
		`ws-connect="/leaderboard-ws"`, `ws-connect="/buzzed-in-ws"`,
		`id="leaderboard-table"`, `id="buzzed-in-table"`,
		"Top players by score", "Players ranked by reaction speed")
	if strings.Contains(body, "Admin Panel") {
		t.Errorf("game page must not include the admin controls")
	}
}

// ---------------------------------------------------------------- Admin

func TestAdminPage(t *testing.T) {
	resetStore(t)
	addPlayer(t, "alice")
	addPlayer(t, "bob smith")

	body := assertPage(t, serve(Admin, httptest.NewRequest("GET", "/admin", nil)),
		"Admin Panel",
		`name="password"`,
		"Add To Score", "Clear Score", "Remove Player", "Reset Buzzers", "Reset Game",
		`hx-post="/auth/reset-buzzers"`, `hx-post="/auth/reset-game"`,
		`hx-put="/auth/player"`, `hx-delete="/auth/player"`,
		`ws-connect="/players-ws"`,
		`ws-connect="/leaderboard-ws"`, `ws-connect="/buzzed-in-ws"`,
		"[Select Player]",
		`<option value="alice">`, `<option value="bob smith">`,
	)
	_ = body
}

func TestAdminPage_NoPlayers(t *testing.T) {
	resetStore(t)
	body := assertPage(t, serve(Admin, httptest.NewRequest("GET", "/admin", nil)), "[Select Player]")
	if strings.Contains(body, "<option value=\"") && strings.Count(body, `<option value="`) > 1 {
		t.Errorf("only the placeholder option expected, body has %d options", strings.Count(body, "<option"))
	}
}

// ---------------------------------------------------------------- Pages

func TestPagesPage(t *testing.T) {
	body := assertPage(t, serve(Pages, httptest.NewRequest("GET", "/pages", nil)), "Pages")
	for _, p := range []struct{ title, path string }{
		{"Home", "/"},
		{"Join", "/join"},
		{"Leaderboard", "/leaderboard"},
		{"Buzzed In", "/buzzed-in"},
		{"Game Info", "/game"},
		{"Admin", "/admin"},
	} {
		if !strings.Contains(body, ">"+p.title+"</h2>") {
			t.Errorf("missing page title %q", p.title)
		}
		if !strings.Contains(body, `href="`+p.path+`"`) {
			t.Errorf("missing link to %q", p.path)
		}
	}
}

// every page linked from /pages must exist as a route on the pages list
func TestPagesData_PathsAreUnique(t *testing.T) {
	body := serve(Pages, httptest.NewRequest("GET", "/pages", nil)).Body.String()
	seen := map[string]bool{}
	for _, seg := range strings.Split(body, `href="`)[1:] {
		href := seg[:strings.Index(seg, `"`)]
		if strings.HasPrefix(href, "/public") {
			continue
		}
		if seen[href] {
			t.Errorf("duplicate link %q", href)
		}
		seen[href] = true
	}
}

// the data types the handlers hand to the templates are stable
var (
	_ = AdminData{Leaderboard: ws_handlers.LeaderboardData{}}
	_ = GameData{}
	_ = PlayData{}
	_ = JoinData{}
	_ = HomeData{}
)

// names are validated before they reach a page, but the templates must also
// escape them on their own in case validation ever lets something through.
func TestPages_EscapeNamesEvenIfValidationMissesThem(t *testing.T) {
	const evil = `x"<script>y</script>`

	t.Run("home", func(t *testing.T) {
		w := httptest.NewRecorder()
		handlers.RenderTemplate(w, "home.html", HomeData{Name: evil})
		if strings.Contains(w.Body.String(), "<script>y") {
			t.Error("home page rendered an unescaped name")
		}
	})
	t.Run("admin dropdown", func(t *testing.T) {
		w := httptest.NewRecorder()
		handlers.RenderTemplate(w, "admin.html", AdminData{PlayerList: []string{evil}})
		if strings.Contains(w.Body.String(), "<script>y") {
			t.Error("admin page rendered an unescaped name")
		}
	})
}

func TestPlayerNamesWithMarkupAreRejectedAtTheStore(t *testing.T) {
	resetStore(t)
	for _, name := range []string{`x"<y`, "x<script>", "<b>x</b>"} {
		if _, err := shared.PlayerStore.InsertPlayer(name); err == nil {
			t.Errorf("InsertPlayer(%q) succeeded, want a validation error", name)
		}
	}
}

// Join used to dereference QrCodeObj before checking QrCodeErr and would panic
// if the code could not be generated.
func TestJoin_SurvivesQRCodeFailure(t *testing.T) {
	oldObj, oldErr := handlers.QrCodeObj, handlers.QrCodeErr
	t.Cleanup(func() { handlers.QrCodeObj, handlers.QrCodeErr = oldObj, oldErr })
	handlers.QrCodeObj, handlers.QrCodeErr = nil, errors.New("boom")

	assertPage(t, serve(Join, httptest.NewRequest("GET", "/join", nil)), "Scan the QR code to join the game")
}
