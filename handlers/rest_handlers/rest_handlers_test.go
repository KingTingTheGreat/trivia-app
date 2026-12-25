package rest_handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
	"trivia-app/shared"
	"trivia-app/util"
)

func TestMain(m *testing.M) {
	go shared.PlayerStore.Start()
	os.Exit(m.Run())
}

// ---------------------------------------------------------------- helpers

// drainSignals empties the broadcast channels. The handlers push to them from
// goroutines and nothing consumes them in this package.
func drainSignals() {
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

// reset starts a test from an empty store and empty signal channels
func reset(t *testing.T) {
	t.Helper()
	clean := func() {
		shared.PlayerStore.ResetGame()
		time.Sleep(15 * time.Millisecond) // let handler goroutines finish sending
		drainSignals()
	}
	clean()
	t.Cleanup(clean)
}

// expectSignal fails unless a signal arrives on ch
func expectSignal(t *testing.T, name string, ch <-chan bool) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Errorf("expected a signal on %s", name)
	}
}

// expectNoSignal fails if a signal arrives on ch
func expectNoSignal(t *testing.T, name string, ch <-chan bool) {
	t.Helper()
	select {
	case <-ch:
		t.Errorf("unexpected signal on %s", name)
	case <-time.After(60 * time.Millisecond):
	}
}

func addPlayer(t *testing.T, name string) string {
	t.Helper()
	token, err := shared.PlayerStore.InsertPlayer(name)
	if err != nil {
		t.Fatalf("InsertPlayer(%q): %v", name, err)
	}
	return token
}

func player(t *testing.T, token string) shared.Player {
	t.Helper()
	p, ok := shared.PlayerStore.GetPlayer(token)
	if !ok {
		t.Fatalf("player for token %q not found", token)
	}
	return p
}

func formReq(method, target string, form url.Values, htmx bool) *http.Request {
	var r *http.Request
	if form != nil {
		r = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	if htmx {
		r.Header.Set("Hx-Request", "true")
	}
	return r
}

func withCookie(r *http.Request, token string) *http.Request {
	r.AddCookie(&http.Cookie{Name: util.COOKIE_NAME, Value: token})
	return r
}

func do(h http.HandlerFunc, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func tokenCookie(w *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == util.COOKIE_NAME {
			return c
		}
	}
	return nil
}

func assertBody(t *testing.T, w *httptest.ResponseRecorder, status int, bodyContains string) {
	t.Helper()
	if w.Code != status {
		t.Errorf("status = %d, want %d (body %q)", w.Code, status, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), bodyContains) {
		t.Errorf("body %q does not contain %q", w.Body.String(), bodyContains)
	}
}

func playerCount() int { return len(shared.PlayerStore.AllPlayers()) }

// ---------------------------------------------------------------- Health

func TestHealth(t *testing.T) {
	w := do(Health, httptest.NewRequest("GET", "/health", nil))
	assertBody(t, w, http.StatusOK, "OK")
	if w.Body.String() != "OK" {
		t.Errorf("body = %q, want exactly OK", w.Body.String())
	}
}

// ---------------------------------------------------------------- GetPlayer

func TestGetPlayer(t *testing.T) {
	reset(t)
	tok := addPlayer(t, "alice")
	other := addPlayer(t, "bob")
	_ = other

	tests := []struct {
		name   string
		target string
		cookie string
		status int
		body   string
	}{
		{"no cookie", "/player?name=alice", "", http.StatusBadRequest, util.NO_COOKIE},
		{"unknown token", "/player?name=alice", "not-a-token", http.StatusBadRequest, util.INVALID_TOKEN},
		{"missing name", "/player", tok, http.StatusBadRequest, util.NOT_FOUND},
		{"empty name", "/player?name=", tok, http.StatusBadRequest, util.NOT_FOUND},
		{"someone else's name", "/player?name=bob", tok, http.StatusBadRequest, util.NOT_FOUND},
		{"wrong case", "/player?name=ALICE", tok, http.StatusBadRequest, util.NOT_FOUND},
		{"ok", "/player?name=alice", tok, http.StatusOK, "OK"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", tt.target, nil)
			if tt.cookie != "" {
				withCookie(r, tt.cookie)
			}
			assertBody(t, do(GetPlayer, r), tt.status, tt.body)
		})
	}
}

func TestGetPlayer_HTMXErrorsRenderComponent(t *testing.T) {
	reset(t)
	r := httptest.NewRequest("GET", "/player?name=x", nil)
	r.Header.Set("Hx-Request", "true")
	w := do(GetPlayer, r)
	assertBody(t, w, http.StatusOK, `id="error-message"`)
	assertBody(t, w, http.StatusOK, util.NO_COOKIE)
}

// ---------------------------------------------------------------- PostNewPlayer

func TestPostNewPlayer_NewPlayer(t *testing.T) {
	reset(t)
	w := do(PostNewPlayer, formReq("POST", "/player", url.Values{"name": {"alice"}}, false))

	if w.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", w.Code)
	}
	if loc := w.Header().Get("Location"); loc != "/play/alice" {
		t.Errorf("Location = %q, want /play/alice", loc)
	}
	if loc := w.Header().Get("HX-Location"); loc != "/play/alice" {
		t.Errorf("HX-Location = %q, want /play/alice", loc)
	}

	c := tokenCookie(w)
	if c == nil || c.Value == "" {
		t.Fatalf("no token cookie set: %v", w.Result().Cookies())
	}
	if c.Expires.Before(time.Now().Add(300 * 24 * time.Hour)) {
		t.Errorf("cookie should live about a year, expires %v", c.Expires)
	}
	p := player(t, c.Value)
	if p.Name != "alice" || p.Score != 0 || !p.ButtonReady || !p.BuzzedIn.IsZero() {
		t.Errorf("unexpected new player state: %+v", p)
	}
	if p.ButtonColor == "" {
		t.Errorf("new player should be assigned a button color")
	}

	expectSignal(t, "PlayerListChan", shared.PlayerListChan)
	expectSignal(t, "LeaderboardChan", shared.LeaderboardChan)
}

func TestPostNewPlayer_HTMXRedirect(t *testing.T) {
	reset(t)
	w := do(PostNewPlayer, formReq("POST", "/player", url.Values{"name": {"alice"}}, true))
	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200 for htmx", w.Code)
	}
	if loc := w.Header().Get("HX-Location"); loc != "/play/alice" {
		t.Errorf("HX-Location = %q, want /play/alice", loc)
	}
	if tokenCookie(w) == nil {
		t.Errorf("token cookie missing")
	}
}

func TestPostNewPlayer_InvalidNames(t *testing.T) {
	const msg = util.NAME_RULE
	for _, name := range []string{"", "   ", "bad#name", "per%cent", "é", "tab\tname", "a'b", "a<b", "a/b", "a+b", "a.b", "<script>x</script>"} {
		t.Run(name, func(t *testing.T) {
			reset(t)
			w := do(PostNewPlayer, formReq("POST", "/player", url.Values{"name": {name}}, true))
			assertBody(t, w, http.StatusOK, msg)
			assertBody(t, w, http.StatusOK, `id="error-message"`)
			if tokenCookie(w) != nil {
				t.Errorf("no cookie should be set for an invalid name")
			}
			if n := playerCount(); n != 0 {
				t.Errorf("no player should be created, have %d", n)
			}
			expectNoSignal(t, "PlayerListChan", shared.PlayerListChan)
		})
	}
}

func TestPostNewPlayer_NameWithSpacesIsTrimmedAndEscaped(t *testing.T) {
	reset(t)
	w := do(PostNewPlayer, formReq("POST", "/player", url.Values{"name": {"  Bob Smith  "}}, false))
	if loc := w.Header().Get("Location"); loc != "/play/Bob%20Smith" {
		t.Errorf("Location = %q, want /play/Bob%%20Smith", loc)
	}
	c := tokenCookie(w)
	if c == nil {
		t.Fatal("no cookie")
	}
	if p := player(t, c.Value); p.Name != "Bob Smith" {
		t.Errorf("stored name = %q, want trimmed %q", p.Name, "Bob Smith")
	}
}

func TestPostNewPlayer_AllowedPunctuation(t *testing.T) {
	for _, name := range []string{"a-b", "a_b", "a b", "Player1", "UPPER"} {
		t.Run(name, func(t *testing.T) {
			reset(t)
			w := do(PostNewPlayer, formReq("POST", "/player", url.Values{"name": {name}}, false))
			if w.Code != http.StatusSeeOther {
				t.Fatalf("status = %d, want 303 (body %q)", w.Code, w.Body.String())
			}
		})
	}
}

func TestPostNewPlayer_DuplicateName(t *testing.T) {
	reset(t)
	addPlayer(t, "alice")
	drainSignals()

	for _, name := range []string{"alice", "ALICE", " Alice "} {
		w := do(PostNewPlayer, formReq("POST", "/player", url.Values{"name": {name}}, true))
		assertBody(t, w, http.StatusOK, "a player with this name already exists")
		if tokenCookie(w) != nil {
			t.Errorf("name %q: no cookie should be set for a rejected name", name)
		}
	}
	if n := playerCount(); n != 1 {
		t.Errorf("player count = %d, want 1", n)
	}
	expectNoSignal(t, "PlayerListChan", shared.PlayerListChan)
}

func TestPostNewPlayer_SessionRecovery(t *testing.T) {
	reset(t)
	tok := addPlayer(t, "alice")
	drainSignals()

	for _, name := range []string{"alice", "Alice"} {
		r := withCookie(formReq("POST", "/player", url.Values{"name": {name}}, false), tok)
		w := do(PostNewPlayer, r)
		if w.Code != http.StatusSeeOther {
			t.Fatalf("name %q: status = %d, want 303", name, w.Code)
		}
		// always the stored spelling ("alice"), whatever was typed
		if loc := w.Header().Get("Location"); loc != "/play/alice" {
			t.Errorf("name %q: Location = %q, want /play/alice", name, loc)
		}
		if tokenCookie(w) != nil {
			t.Errorf("name %q: a recovered session must not get a new cookie", name)
		}
	}
	if n := playerCount(); n != 1 {
		t.Errorf("player count = %d, want 1", n)
	}
	expectNoSignal(t, "PlayerListChan", shared.PlayerListChan)
}

func TestPostNewPlayer_StaleCookieCreatesNewPlayer(t *testing.T) {
	reset(t)
	r := withCookie(formReq("POST", "/player", url.Values{"name": {"alice"}}, false), "token-from-old-server")
	w := do(PostNewPlayer, r)
	c := tokenCookie(w)
	if w.Code != http.StatusSeeOther || c == nil || c.Value == "token-from-old-server" {
		t.Fatalf("stale cookie should be replaced: status %d cookie %v", w.Code, c)
	}
	if p := player(t, c.Value); p.Name != "alice" {
		t.Errorf("player = %+v", p)
	}
}

// a device that already has a player can join as someone else; it gets a new token
func TestPostNewPlayer_ExistingCookieDifferentName(t *testing.T) {
	reset(t)
	oldTok := addPlayer(t, "alice")
	r := withCookie(formReq("POST", "/player", url.Values{"name": {"bob"}}, false), oldTok)
	w := do(PostNewPlayer, r)

	c := tokenCookie(w)
	if c == nil || c.Value == oldTok {
		t.Fatalf("expected a fresh token, got %v", c)
	}
	if n := playerCount(); n != 2 {
		t.Errorf("player count = %d, want 2", n)
	}
	if player(t, oldTok).Name != "alice" || player(t, c.Value).Name != "bob" {
		t.Errorf("tokens map to the wrong players")
	}
}

func TestPostNewPlayer_TokensAreUnique(t *testing.T) {
	reset(t)
	seen := map[string]bool{}
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		w := do(PostNewPlayer, formReq("POST", "/player", url.Values{"name": {name}}, false))
		c := tokenCookie(w)
		if c == nil || seen[c.Value] {
			t.Fatalf("token for %q missing or repeated: %v", name, c)
		}
		seen[c.Value] = true
	}
}

// ---------------------------------------------------------------- UpdatePlayer

func updateReq(vals url.Values, htmx bool) *http.Request {
	return formReq("PUT", "/auth/player?"+vals.Encode(), nil, htmx)
}

func TestUpdatePlayer_ScoreChanges(t *testing.T) {
	reset(t)
	tok := addPlayer(t, "alice")

	steps := []struct {
		amount string
		want   int
	}{{"5", 5}, {"10", 15}, {"-3", 12}, {"+1", 13}, {"0", 13}, {"-20", -7}}
	for _, s := range steps {
		w := do(UpdatePlayer, updateReq(url.Values{"name": {"alice"}, "action": {"update"}, "amount": {s.amount}}, false))
		assertBody(t, w, http.StatusOK, "success")
		if got := player(t, tok).Score; got != s.want {
			t.Fatalf("after amount %s: score = %d, want %d", s.amount, got, s.want)
		}
	}
	expectSignal(t, "LeaderboardChan", shared.LeaderboardChan)
}

func TestUpdatePlayer_UpdatesLastUpdate(t *testing.T) {
	reset(t)
	tok := addPlayer(t, "alice")
	before := player(t, tok).LastUpdate
	time.Sleep(3 * time.Millisecond)
	do(UpdatePlayer, updateReq(url.Values{"name": {"alice"}, "action": {"update"}, "amount": {"1"}}, false))
	if !player(t, tok).LastUpdate.After(before) {
		t.Errorf("LastUpdate should advance after a score update")
	}
}

func TestUpdatePlayer_NameAndActionAreCaseInsensitive(t *testing.T) {
	reset(t)
	tok := addPlayer(t, "Alice")
	w := do(UpdatePlayer, updateReq(url.Values{"name": {"ALICE"}, "action": {"UPDATE"}, "amount": {"4"}}, false))
	assertBody(t, w, http.StatusOK, "success")
	if got := player(t, tok).Score; got != 4 {
		t.Errorf("score = %d, want 4", got)
	}
}

func TestUpdatePlayer_Clear(t *testing.T) {
	reset(t)
	tok := addPlayer(t, "alice")
	do(UpdatePlayer, updateReq(url.Values{"name": {"alice"}, "action": {"update"}, "amount": {"25"}}, false))
	drainSignals()

	w := do(UpdatePlayer, updateReq(url.Values{"name": {"alice"}, "action": {"clear"}}, false))
	assertBody(t, w, http.StatusOK, "success")
	if got := player(t, tok).Score; got != 0 {
		t.Errorf("score after clear = %d, want 0", got)
	}
	expectSignal(t, "LeaderboardChan", shared.LeaderboardChan)
}

func TestUpdatePlayer_OnlyTouchesNamedPlayer(t *testing.T) {
	reset(t)
	a := addPlayer(t, "alice")
	b := addPlayer(t, "bob")
	do(UpdatePlayer, updateReq(url.Values{"name": {"alice"}, "action": {"update"}, "amount": {"9"}}, false))
	if player(t, a).Score != 9 || player(t, b).Score != 0 {
		t.Errorf("scores alice=%d bob=%d", player(t, a).Score, player(t, b).Score)
	}
}

func TestUpdatePlayer_Errors(t *testing.T) {
	tests := []struct {
		name string
		vals url.Values
		want string
	}{
		{"no name", url.Values{"action": {"update"}, "amount": {"1"}}, util.NO_NAME},
		{"unknown player", url.Values{"name": {"ghost"}, "action": {"update"}, "amount": {"1"}}, util.NOT_FOUND},
		{"missing amount", url.Values{"name": {"alice"}, "action": {"update"}}, "no amount provided"},
		{"non-numeric amount", url.Values{"name": {"alice"}, "action": {"update"}, "amount": {"abc"}}, "invalid amount"},
		{"decimal amount", url.Values{"name": {"alice"}, "action": {"update"}, "amount": {"1.5"}}, "invalid amount"},
		{"missing action", url.Values{"name": {"alice"}}, util.INVALID_ACTION},
		{"unknown action", url.Values{"name": {"alice"}, "action": {"explode"}}, util.INVALID_ACTION},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reset(t)
			tok := addPlayer(t, "alice")

			w := do(UpdatePlayer, updateReq(tt.vals, false))
			assertBody(t, w, http.StatusBadRequest, tt.want)
			if got := player(t, tok).Score; got != 0 {
				t.Errorf("a rejected request must not change the score, got %d", got)
			}
			expectNoSignal(t, "LeaderboardChan", shared.LeaderboardChan)

			// htmx clients get the error rendered as a component instead of a 400
			w = do(UpdatePlayer, updateReq(tt.vals, true))
			assertBody(t, w, http.StatusOK, tt.want)
			assertBody(t, w, http.StatusOK, `id="error-message"`)
		})
	}
}

func TestUpdatePlayer_ReadsFormBody(t *testing.T) {
	reset(t)
	tok := addPlayer(t, "alice")
	r := formReq("PUT", "/auth/player", url.Values{"name": {"alice"}, "action": {"update"}, "amount": {"6"}}, false)
	assertBody(t, do(UpdatePlayer, r), http.StatusOK, "success")
	if got := player(t, tok).Score; got != 6 {
		t.Errorf("score = %d, want 6", got)
	}
}

func TestUpdatePlayer_HTMXSuccessHasNoBody(t *testing.T) {
	reset(t)
	addPlayer(t, "alice")
	w := do(UpdatePlayer, updateReq(url.Values{"name": {"alice"}, "action": {"clear"}}, true))
	if w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Errorf("htmx success: status %d body %q, want 200 and empty", w.Code, w.Body.String())
	}
}

// ---------------------------------------------------------------- RemovePlayer

func TestRemovePlayer(t *testing.T) {
	reset(t)
	a := addPlayer(t, "alice")
	b := addPlayer(t, "bob")

	w := do(RemovePlayer, formReq("DELETE", "/auth/player?name=alice", nil, false))
	assertBody(t, w, http.StatusOK, "success")

	if _, ok := shared.PlayerStore.GetPlayer(a); ok {
		t.Errorf("alice should be gone")
	}
	if _, ok := shared.PlayerStore.GetPlayer(b); !ok {
		t.Errorf("bob should remain")
	}
	if _, ok := shared.PlayerStore.NameToToken("alice"); ok {
		t.Errorf("alice's name should be free again")
	}
	expectSignal(t, "PlayerListChan", shared.PlayerListChan)
	expectSignal(t, "BuzzedInChan", shared.BuzzedInChan)
	expectSignal(t, "LeaderboardChan", shared.LeaderboardChan)
}

func TestRemovePlayer_NameInBody(t *testing.T) {
	reset(t)
	a := addPlayer(t, "alice")
	w := do(RemovePlayer, formReq("DELETE", "/auth/player", url.Values{"name": {"alice"}}, false))
	assertBody(t, w, http.StatusOK, "success")
	if _, ok := shared.PlayerStore.GetPlayer(a); ok {
		t.Errorf("alice should be gone")
	}
}

func TestRemovePlayer_NameCanBeReused(t *testing.T) {
	reset(t)
	old := addPlayer(t, "alice")
	do(RemovePlayer, formReq("DELETE", "/auth/player?name=alice", nil, false))
	fresh := addPlayer(t, "alice")
	if fresh == old {
		t.Errorf("a re-created player must get a new token")
	}
}

func TestRemovePlayer_Errors(t *testing.T) {
	reset(t)
	addPlayer(t, "alice")

	assertBody(t, do(RemovePlayer, formReq("DELETE", "/auth/player", nil, false)), http.StatusBadRequest, util.NO_NAME)
	assertBody(t, do(RemovePlayer, formReq("DELETE", "/auth/player?name=ghost", nil, false)), http.StatusBadRequest, util.NOT_FOUND)
	assertBody(t, do(RemovePlayer, formReq("DELETE", "/auth/player?name=ghost", nil, true)), http.StatusOK, `id="error-message"`)
	if n := playerCount(); n != 1 {
		t.Errorf("player count = %d, want 1", n)
	}
	expectNoSignal(t, "PlayerListChan", shared.PlayerListChan)
}

// htmx sends DELETE parameters in the query string; net/http does not parse DELETE bodies
func TestRemovePlayer_NameIsCaseInsensitive(t *testing.T) {
	reset(t)
	addPlayer(t, "Alice")
	r := formReq("DELETE", "/auth/player?name=ALICE", nil, false)
	assertBody(t, do(RemovePlayer, r), http.StatusOK, "success")
	if n := playerCount(); n != 0 {
		t.Errorf("player count = %d, want 0", n)
	}
}

// ---------------------------------------------------------------- ResetBuzzers

func TestResetBuzzers(t *testing.T) {
	reset(t)
	a := addPlayer(t, "alice")
	b := addPlayer(t, "bob")
	c := addPlayer(t, "carol")
	for _, tc := range []struct{ tok, name string }{{a, "alice"}, {b, "bob"}} {
		if err := shared.PlayerStore.BuzzIn(tc.tok, tc.name); err != nil {
			t.Fatal(err)
		}
	}
	// scores survive a buzzer reset
	five := 5
	shared.PlayerStore.PutPlayer(a, shared.UpdatePlayer{ScoreDiff: &five})

	w := do(ResetBuzzers, formReq("POST", "/auth/reset-buzzers", nil, false))
	assertBody(t, w, http.StatusOK, "success")

	for _, tok := range []string{a, b, c} {
		p := player(t, tok)
		if !p.BuzzedIn.IsZero() || !p.ButtonReady {
			t.Errorf("%s: want buzzer reset, got BuzzedIn=%v ButtonReady=%v", p.Name, p.BuzzedIn, p.ButtonReady)
		}
	}
	if got := player(t, a).Score; got != 5 {
		t.Errorf("score = %d, want it preserved", got)
	}
	expectSignal(t, "BuzzedInChan", shared.BuzzedInChan)
}

func TestResetBuzzers_NoPlayers(t *testing.T) {
	reset(t)
	assertBody(t, do(ResetBuzzers, formReq("POST", "/auth/reset-buzzers", nil, false)), http.StatusOK, "success")
}

func TestResetBuzzers_PlayerCanBuzzAgain(t *testing.T) {
	reset(t)
	tok := addPlayer(t, "alice")
	shared.PlayerStore.BuzzIn(tok, "alice")
	first := player(t, tok).BuzzedIn

	do(ResetBuzzers, formReq("POST", "/auth/reset-buzzers", nil, false))
	time.Sleep(3 * time.Millisecond)
	shared.PlayerStore.BuzzIn(tok, "alice")
	if got := player(t, tok).BuzzedIn; got.IsZero() || !got.After(first) {
		t.Errorf("second round BuzzedIn = %v, want after %v", got, first)
	}
}

// ---------------------------------------------------------------- ResetGame

func TestResetGame(t *testing.T) {
	reset(t)
	a := addPlayer(t, "alice")
	addPlayer(t, "bob")
	drainSignals()

	w := do(ResetGame, formReq("POST", "/auth/reset-game", nil, false))
	assertBody(t, w, http.StatusOK, "success")

	if n := playerCount(); n != 0 {
		t.Errorf("player count = %d, want 0", n)
	}
	if _, ok := shared.PlayerStore.GetPlayer(a); ok {
		t.Errorf("old tokens must be invalid after a game reset")
	}
	if _, ok := shared.PlayerStore.NameToToken("alice"); ok {
		t.Errorf("names must be free after a game reset")
	}
	expectSignal(t, "BuzzedInChan", shared.BuzzedInChan)
	expectSignal(t, "LeaderboardChan", shared.LeaderboardChan)
	expectSignal(t, "PlayerListChan", shared.PlayerListChan)

	// names can be reused
	addPlayer(t, "alice")
}

func TestResetGame_HTMXSuccessHasNoBody(t *testing.T) {
	reset(t)
	w := do(ResetGame, formReq("POST", "/auth/reset-game", nil, true))
	if w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Errorf("status %d body %q", w.Code, w.Body.String())
	}
}
