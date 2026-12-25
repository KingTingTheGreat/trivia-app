package integration

import (
	"fmt"
	"github.com/gorilla/websocket"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
	"trivia-app/shared"
)

func TestBuzzFlow(t *testing.T) {
	a := newApp(t)

	lb, lbInit := a.observer("/leaderboard-ws")
	bi, biInit := a.observer("/buzzed-in-ws")
	pl, plInit := a.observer("/players-ws")

	if !strings.Contains(lbInit, "leaderboard-table") || !strings.Contains(lbInit, "will appear here once they join") {
		t.Errorf("empty leaderboard state = %q", lbInit)
	}
	if !strings.Contains(biInit, "buzzed-in-table") || !strings.Contains(biInit, "once they buzz in") {
		t.Errorf("empty buzzed-in state = %q", biInit)
	}
	if !strings.Contains(plInit, "[Select Player]") {
		t.Errorf("empty player list state = %q", plInit)
	}

	// join
	p := a.joinedPlayer("Alice")
	lb.readUntil("Alice on the leaderboard", 2*time.Second, has("Alice"))
	pl.readUntil("Alice in the dropdown", 2*time.Second, has(`<option value="Alice">`))

	// connect: the server verifies the player and pushes the current screen
	screen := p.connect()
	for _, want := range []string{`id="player-data"`, "Score: 0", "BUZZ IN"} {
		if !strings.Contains(screen, want) {
			t.Errorf("first screen missing %q: %q", want, screen)
		}
	}

	// buzz
	p.buzz()
	bi.readUntil("Alice in buzzed-in", 2*time.Second, has("Alice"))
	// the player's own screen flips to the waiting state
	p.ws.readUntil("disabled button", 2*time.Second, has("Wait"))

	// a second buzz does not move her buzz time
	tok, _ := shared.PlayerStore.NameToToken("Alice")
	first, _ := shared.PlayerStore.GetPlayer(tok)
	p.buzz()
	// and it triggers no buzzed-in broadcast or screen update
	bi.expectNothing(150 * time.Millisecond)
	p.ws.expectNothing(50 * time.Millisecond)
	second, _ := shared.PlayerStore.GetPlayer(tok)
	if !second.BuzzedIn.Equal(first.BuzzedIn) {
		t.Errorf("buzz time moved from %v to %v", first.BuzzedIn, second.BuzzedIn)
	}

	// admin awards points: leaderboard and the player's screen both update
	res := a.admin("PUT", "/auth/player", url.Values{"name": {"Alice"}, "action": {"update"}, "amount": {"15"}})
	if res.Code != 200 {
		t.Fatalf("update: %d %q", res.Code, res.Body)
	}
	lb.readUntil("15 points", 2*time.Second, has("15"))
	p.ws.readUntil("score on the player's screen", 2*time.Second, has("Score: 15"))

	// reset buzzers: buzzed-in empties, the player's button comes back
	if res := a.admin("POST", "/auth/reset-buzzers", nil); res.Code != 200 {
		t.Fatalf("reset-buzzers: %d", res.Code)
	}
	bi.readUntil("empty buzzed-in", 2*time.Second, all(has("once they buzz in"), hasNot("Alice")))
	p.ws.readUntil("ready button", 2*time.Second, has("BUZZ IN"))

	// and she can buzz again
	p.buzz()
	bi.readUntil("Alice buzzed again", 2*time.Second, has("Alice"))
}

func TestBuzzOrderFollowsArrivalOrder(t *testing.T) {
	a := newApp(t)
	bi, _ := a.observer("/buzzed-in-ws")

	names := []string{"Third", "First", "Second"}
	players := map[string]*player{}
	for _, n := range names {
		players[n] = a.connectedPlayer(n)
	}

	for _, n := range []string{"First", "Second", "Third"} {
		players[n].buzz()
		bi.readUntil(n+" listed", 2*time.Second, has(n))
		time.Sleep(5 * time.Millisecond)
	}

	// re-read the authoritative state through a fresh observer
	_, state := a.observer("/buzzed-in-ws")
	f, s, th := indexOf(state, "First"), indexOf(state, "Second"), indexOf(state, "Third")
	if !(f >= 0 && f < s && s < th) {
		t.Errorf("rows are not in buzz order (First@%d Second@%d Third@%d)", f, s, th)
	}
}

func TestBuzzingAsSomeoneElseIsIgnored(t *testing.T) {
	a := newApp(t)
	bi, _ := a.observer("/buzzed-in-ws")
	mallory := a.connectedPlayer("Mallory")
	a.connectedPlayer("Victim")

	// Mallory's connection tries to buzz in using Victim's name
	mallory.ws.send("Victim", mallory.url)
	bi.expectNothing(200 * time.Millisecond)

	_, state := a.observer("/buzzed-in-ws")
	if strings.Contains(state, "Victim") || strings.Contains(state, "Mallory") {
		t.Errorf("a spoofed buzz changed the buzzed-in list: %q", state)
	}
	// Mallory's own buzz still works afterwards
	mallory.buzz()
	bi.readUntil("Mallory", 2*time.Second, has("Mallory"))
}

func TestGarbageMessagesAfterVerificationDoNotKillTheConnection(t *testing.T) {
	a := newApp(t)
	bi, _ := a.observer("/buzzed-in-ws")
	p := a.connectedPlayer("Hank")

	for _, junk := range []string{"not json", "{", "[]", "\x1F", ""} {
		if err := p.ws.conn.WriteMessage(1, []byte(junk)); err != nil {
			t.Fatalf("write %q: %v", junk, err)
		}
	}
	p.buzz()
	bi.readUntil("Hank after garbage", 2*time.Second, has("Hank"))
}

func TestVerificationRejections(t *testing.T) {
	a := newApp(t)
	owner := a.joinedPlayer("Ivy")
	a.joinedPlayer("Jack")

	tests := []struct {
		name string
		send func(w *wsConn)
	}{
		{"wrong player name in the page url", func(w *wsConn) { w.send("", a.srv.URL+"/play/Jack") }},
		{"no url at all", func(w *wsConn) { w.send("", "") }},
		{"url without a name", func(w *wsConn) { w.send("", a.srv.URL+"/play/") }},
		{"not json", func(w *wsConn) { w.conn.WriteMessage(1, []byte("hello")) }},
		{"empty message", func(w *wsConn) { w.conn.WriteMessage(1, []byte("")) }},
		{"case differs", func(w *wsConn) { w.send("", a.srv.URL+"/play/ivy") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := a.dial("/buzz", owner.client.cookies())
			tt.send(w)
			// 1008 tells the page to go home instead of retrying like it does for a dropped connection
			if ce := w.expectClosed(3 * time.Second); ce == nil || ce.Code != websocket.ClosePolicyViolation {
				t.Errorf("closed with %v, want close code %d", ce, websocket.ClosePolicyViolation)
			}
		})
	}

	// none of the rejected attempts registered a websocket
	tok, _ := shared.PlayerStore.NameToToken("Ivy")
	if p, _ := shared.PlayerStore.GetPlayer(tok); p.Websocket != nil {
		t.Error("a rejected verification left a websocket registered on the player")
	}
}

func TestBuzzSocketRequiresAPlayerCookie(t *testing.T) {
	a := newApp(t)

	t.Run("no cookie", func(t *testing.T) {
		_, res, err := a.dialWith("/buzz", nil, "localhost:8080")
		if err == nil {
			t.Fatal("websocket handshake succeeded without a cookie")
		}
		if res != nil && res.StatusCode != 303 {
			t.Errorf("status = %d, want a redirect", res.StatusCode)
		}
	})
	t.Run("cookie for a removed player", func(t *testing.T) {
		p := a.joinedPlayer("Gone")
		cookies := p.client.cookies()
		a.admin("DELETE", "/auth/player", url.Values{"name": {"Gone"}})
		if _, _, err := a.dialWith("/buzz", cookies, "localhost:8080"); err == nil {
			t.Error("handshake succeeded with a removed player's cookie")
		}
	})
}

func TestOriginCheck(t *testing.T) {
	a := newApp(t)
	p := a.joinedPlayer("Kim")

	for _, host := range []string{"evil.example.com", "localhost:9999", "127.0.0.1:80"} {
		t.Run("rejects "+host, func(t *testing.T) {
			_, res, err := a.dialWith("/buzz", p.client.cookies(), host)
			if err == nil {
				t.Fatal("handshake succeeded for a disallowed host")
			}
			if res == nil || res.StatusCode != 403 {
				t.Errorf("response = %v, want 403", res)
			}
		})
	}
	for _, path := range []string{"/leaderboard-ws", "/buzzed-in-ws", "/players-ws"} {
		if _, _, err := a.dialWith(path, nil, "evil.example.com"); err == nil {
			t.Errorf("%s accepted a disallowed host", path)
		}
	}
	for _, host := range []string{"localhost:8080", "127.0.0.1:8080"} {
		w, _, err := a.dialWith("/buzz", p.client.cookies(), host)
		if err != nil {
			t.Errorf("host %s rejected: %v", host, err)
			continue
		}
		w.conn.Close()
	}
}

func TestReconnectKeepsPlayerState(t *testing.T) {
	a := newApp(t)
	p := a.connectedPlayer("Lena")
	a.admin("PUT", "/auth/player", url.Values{"name": {"Lena"}, "action": {"update"}, "amount": {"9"}})
	p.ws.readUntil("score", 2*time.Second, has("Score: 9"))
	p.buzz()
	p.ws.readUntil("wait", 2*time.Second, has("Wait"))

	// the phone loses signal: TCP drops with no close frame
	p.ws.conn.UnderlyingConn().Close()
	waitFor(t, "server to notice the drop", func() bool {
		tok, _ := shared.PlayerStore.NameToToken("Lena")
		pl, _ := shared.PlayerStore.GetPlayer(tok)
		return pl.Websocket == nil
	})

	// the page reconnects (htmx does this) with the same cookie and re-verifies
	screen := p.connect()
	if !strings.Contains(screen, "Score: 9") {
		t.Errorf("score lost across reconnect: %q", screen)
	}
	if !strings.Contains(screen, "Wait") {
		t.Errorf("buzzed-in state lost across reconnect: %q", screen)
	}
}

func TestSecondConnectionReplacesFirst(t *testing.T) {
	a := newApp(t)
	first := a.connectedPlayer("Mia")

	// same player opens the page in another tab
	second := &player{name: "Mia", client: first.client, url: first.url}
	second.connect()

	ce := first.ws.expectClosed(3 * time.Second)
	if ce == nil || ce.Code != 4000 || ce.Text != "replaced" {
		t.Errorf("first connection close = %+v, want 4000 \"replaced\"", ce)
	}

	// the replacement works, and the old socket's cleanup did not unregister it
	time.Sleep(100 * time.Millisecond)
	a.admin("PUT", "/auth/player", url.Values{"name": {"Mia"}, "action": {"update"}, "amount": {"4"}})
	second.ws.readUntil("score on the new connection", 2*time.Second, has("Score: 4"))
	bi, _ := a.observer("/buzzed-in-ws")
	second.buzz()
	bi.readUntil("Mia", 2*time.Second, has("Mia"))
}

func TestRemovePlayer(t *testing.T) {
	a := newApp(t)
	lb, _ := a.observer("/leaderboard-ws")
	pl, _ := a.observer("/players-ws")
	bi, _ := a.observer("/buzzed-in-ws")
	p := a.connectedPlayer("Nina")
	other := a.connectedPlayer("Omar")
	p.buzz()
	bi.readUntil("Nina", 2*time.Second, has("Nina"))

	if res := a.admin("DELETE", "/auth/player", url.Values{"name": {"Nina"}}); res.Code != 200 {
		t.Fatalf("remove: %d %q", res.Code, res.Body)
	}

	// the removed player is kicked
	p.ws.expectClosed(3 * time.Second)
	// every view drops them
	lb.readUntil("Nina gone from leaderboard", 2*time.Second, all(has("Omar"), hasNot("Nina")))
	pl.readUntil("Nina gone from dropdown", 2*time.Second, all(has("Omar"), hasNot("Nina")))
	bi.readUntil("Nina gone from buzzed-in", 2*time.Second, hasNot("Nina"))
	// their cookie no longer opens the play page and the name is free again
	if res := p.client.get("/play/Nina"); res.Code != 303 {
		t.Errorf("play page for a removed player: %d", res.Code)
	}
	if res := a.newClient().join("Nina"); !strings.Contains(res.Header.Get("HX-Location"), "/play/Nina") {
		t.Errorf("could not reuse the removed name: %q", res.Body)
	}
	// others are unaffected
	other.ws.expectNothing(100 * time.Millisecond)
}

func TestResetGame(t *testing.T) {
	a := newApp(t)
	lb, _ := a.observer("/leaderboard-ws")
	pl, _ := a.observer("/players-ws")
	p1 := a.connectedPlayer("Pat")
	p2 := a.connectedPlayer("Quinn")
	lb.readUntil("both players", 2*time.Second, all(has("Pat"), has("Quinn")))

	if res := a.admin("POST", "/auth/reset-game", nil); res.Code != 200 {
		t.Fatalf("reset-game: %d", res.Code)
	}

	p1.ws.expectClosed(3 * time.Second)
	p2.ws.expectClosed(3 * time.Second)
	lb.readUntil("empty leaderboard", 2*time.Second, has("once they join"))
	pl.readUntil("empty dropdown", 2*time.Second, all(has("[Select Player]"), hasNot("Pat")))

	if res := p1.client.get("/play/Pat"); res.Code != 303 {
		t.Errorf("old cookie still opens the play page: %d", res.Code)
	}
	if res := a.newClient().join("Pat"); res.Header.Get("HX-Location") == "" {
		t.Errorf("name not reusable after reset: %q", res.Body)
	}
}

func TestScoreUpdatesReorderLeaderboard(t *testing.T) {
	a := newApp(t)
	lb, _ := a.observer("/leaderboard-ws")
	a.joinedPlayer("Low")
	a.joinedPlayer("High")
	lb.readUntil("both", 2*time.Second, all(has("Low"), has("High")))

	a.admin("PUT", "/auth/player", url.Values{"name": {"High"}, "action": {"update"}, "amount": {"100"}})
	msg := lb.readUntil("High first", 2*time.Second, func(s string) bool {
		h, l := indexOf(s, "High"), indexOf(s, "Low")
		return h >= 0 && l >= 0 && h < l && strings.Contains(s, "100")
	})
	_ = msg

	// clearing sends the score back to zero
	a.admin("PUT", "/auth/player", url.Values{"name": {"High"}, "action": {"clear"}})
	lb.readUntil("100 gone", 2*time.Second, hasNot("100"))
	if got := scoreOf(t, "High"); got != 0 {
		t.Errorf("score = %d after clear", got)
	}
}

func TestAdminValidation(t *testing.T) {
	a := newApp(t)
	a.joinedPlayer("Rae")

	tests := []struct {
		name     string
		method   string
		path     string
		form     url.Values
		wantBody string
	}{
		{"update without a name", "PUT", "/auth/player", url.Values{"action": {"update"}, "amount": {"1"}}, "no player selected"},
		{"update unknown player", "PUT", "/auth/player", url.Values{"name": {"Nobody"}, "action": {"update"}, "amount": {"1"}}, "player not found"},
		{"update without amount", "PUT", "/auth/player", url.Values{"name": {"Rae"}, "action": {"update"}}, "no amount provided"},
		{"update with a bad amount", "PUT", "/auth/player", url.Values{"name": {"Rae"}, "action": {"update"}, "amount": {"lots"}}, "invalid amount"},
		{"update with a fractional amount", "PUT", "/auth/player", url.Values{"name": {"Rae"}, "action": {"update"}, "amount": {"1.5"}}, "invalid amount"},
		{"unknown action", "PUT", "/auth/player", url.Values{"name": {"Rae"}, "action": {"explode"}}, "invalid action"},
		{"remove without a name", "DELETE", "/auth/player", nil, "no player selected"},
		{"remove unknown player", "DELETE", "/auth/player", url.Values{"name": {"Nobody"}}, "player not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := a.admin(tt.method, tt.path, tt.form)
			if res.Code != 400 || !strings.Contains(res.Body, tt.wantBody) {
				t.Errorf("got %d %q, want 400 containing %q", res.Code, res.Body, tt.wantBody)
			}
		})
	}
	if got := scoreOf(t, "Rae"); got != 0 {
		t.Errorf("rejected requests changed the score to %d", got)
	}
}

func TestAdminActionsAreCaseInsensitive(t *testing.T) {
	a := newApp(t)
	a.joinedPlayer("Sam")
	for _, action := range []string{"UPDATE", "Update", "update"} {
		if res := a.admin("PUT", "/auth/player", url.Values{"name": {"sam"}, "action": {action}, "amount": {"1"}}); res.Code != 200 {
			t.Errorf("action %q: %d %q", action, res.Code, res.Body)
		}
	}
	if got := scoreOf(t, "Sam"); got != 3 {
		t.Errorf("score = %d, want 3", got)
	}
}

func TestAdminAuth(t *testing.T) {
	a := newApp(t)
	p := a.connectedPlayer("Tess")
	p.buzz()
	waitFor(t, "buzz", func() bool {
		tok, _ := shared.PlayerStore.NameToToken("Tess")
		pl, _ := shared.PlayerStore.GetPlayer(tok)
		return !pl.BuzzedIn.IsZero()
	})

	endpoints := []struct {
		method, path string
		form         url.Values
	}{
		{"POST", "/auth/reset-buzzers", nil},
		{"POST", "/auth/reset-game", nil},
		{"PUT", "/auth/player", url.Values{"name": {"Tess"}, "action": {"update"}, "amount": {"50"}}},
		{"DELETE", "/auth/player", url.Values{"name": {"Tess"}}},
	}
	for _, e := range endpoints {
		for _, pw := range []string{"", "wrong", "Integration-Password"} {
			t.Run(fmt.Sprintf("%s %s pw=%q", e.method, e.path, pw), func(t *testing.T) {
				form := url.Values{}
				for k, v := range e.form {
					form[k] = v
				}
				if pw != "" {
					form.Set("password", pw)
				}
				res := a.newClient().do(e.method, e.path, form, false)
				if res.Code != 401 {
					t.Errorf("status = %d, want 401", res.Code)
				}
			})
		}
	}

	// nothing changed
	tok, ok := shared.PlayerStore.NameToToken("Tess")
	if !ok {
		t.Fatal("player was removed by an unauthorized request")
	}
	pl, _ := shared.PlayerStore.GetPlayer(tok)
	if pl.Score != 0 || pl.BuzzedIn.IsZero() || pl.Websocket == nil {
		t.Errorf("unauthorized requests changed state: %+v", pl)
	}

	// htmx clients get a swappable fragment instead of a 401
	res := a.newClient().do("POST", "/auth/reset-game", url.Values{"password": {"wrong"}}, true)
	if res.Code != 200 || !strings.Contains(res.Body, "incorrect password") {
		t.Errorf("htmx rejection: %d %q", res.Code, res.Body)
	}
}

func TestPlayerListDropdown(t *testing.T) {
	a := newApp(t)
	pl, _ := a.observer("/players-ws")
	for _, n := range []string{"Vera", "Walt", "Xena"} {
		a.joinedPlayer(n)
	}
	pl.readUntil("all three", 2*time.Second, all(has("Vera"), has("Walt"), has("Xena")))

	// a fresh observer (a reconnecting admin page) gets the full list immediately
	_, state := a.observer("/players-ws")
	for _, n := range []string{"Vera", "Walt", "Xena"} {
		if !strings.Contains(state, `<option value="`+n+`">`) {
			t.Errorf("initial dropdown missing %s", n)
		}
	}
}

// each broadcast must contain exactly the current state. a buffer that was never
// reset used to make every broadcast include all the previous ones.
func TestBroadcastsDoNotAccumulate(t *testing.T) {
	a := newApp(t)
	lb, _ := a.observer("/leaderboard-ws")
	a.joinedPlayer("Yara")
	lb.readUntil("Yara", 2*time.Second, has("Yara"))

	for i := 1; i <= 4; i++ {
		a.admin("PUT", "/auth/player", url.Values{"name": {"Yara"}, "action": {"update"}, "amount": {"1"}})
		msg := lb.readUntil(fmt.Sprintf("score %d", i), 2*time.Second, has(fmt.Sprintf(">%d<", i)))
		if n := countIn(msg, "Yara"); n != 1 {
			t.Fatalf("update %d: broadcast mentions Yara %d times, want 1 (buffer accumulating?)", i, n)
		}
		if n := countIn(msg, `id="leaderboard-table"`); n != 1 {
			t.Fatalf("update %d: broadcast has %d leaderboard tables, want 1", i, n)
		}
		time.Sleep(80 * time.Millisecond) // let the 50ms coalescing window pass
	}
}

func TestBurstOfUpdatesIsCoalesced(t *testing.T) {
	a := newApp(t)
	lb, _ := a.observer("/leaderboard-ws")
	a.joinedPlayer("Zed")
	lb.readUntil("Zed", 2*time.Second, has("Zed"))
	time.Sleep(100 * time.Millisecond)

	const updates = 30
	var wg sync.WaitGroup
	for i := 0; i < updates; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.admin("PUT", "/auth/player", url.Values{"name": {"Zed"}, "action": {"update"}, "amount": {"1"}})
		}()
	}
	wg.Wait()

	// collect everything that arrives until the stream goes quiet
	var msgs []string
	for {
		m, err := lb.tryRead(400 * time.Millisecond)
		if err != nil {
			break
		}
		msgs = append(msgs, m)
	}
	if len(msgs) == 0 {
		t.Fatal("no broadcasts after the updates")
	}
	if len(msgs) >= updates {
		t.Errorf("%d broadcasts for %d updates; coalescing is not happening", len(msgs), updates)
	}
	if last := msgs[len(msgs)-1]; !strings.Contains(last, fmt.Sprintf(">%d<", updates)) {
		t.Errorf("the final broadcast does not show the final score %d: %q", updates, last)
	}
	if got := scoreOf(t, "Zed"); got != updates {
		t.Errorf("score = %d, want %d", got, updates)
	}
}

func TestManyPlayersAtOnce(t *testing.T) {
	a := newApp(t)
	bi, _ := a.observer("/buzzed-in-ws")
	const n = 40

	players := make([]*player, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := a.joinedPlayer(fmt.Sprintf("player%02d", i))
			p.connect()
			players[i] = p
		}(i)
	}
	wg.Wait()
	if t.Failed() {
		return
	}

	for _, p := range players {
		wg.Add(1)
		go func(p *player) {
			defer wg.Done()
			p.buzz()
		}(p)
	}
	wg.Wait()

	bi.readUntil("every player listed", 5*time.Second, func(s string) bool {
		for i := 0; i < n; i++ {
			if !strings.Contains(s, fmt.Sprintf("player%02d", i)) {
				return false
			}
		}
		return true
	})
	_, state := a.observer("/buzzed-in-ws")
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("player%02d", i)
		if c := countIn(state, ">"+name+"<"); c != 1 {
			t.Errorf("%s appears %d times in the buzzed-in list, want 1", name, c)
		}
	}
	for _, p := range players {
		tok, _ := shared.PlayerStore.NameToToken(p.name)
		pl, _ := shared.PlayerStore.GetPlayer(tok)
		if pl.BuzzedIn.IsZero() || pl.ButtonReady {
			t.Errorf("%s did not buzz in: %+v", p.name, pl)
		}
	}
}

func TestChurn(t *testing.T) {
	// players joining, reconnecting and leaving while the admin resets things.
	// the point is to let the race detector and the store's invariants catch problems.
	a := newApp(t)
	lb, _ := a.observer("/leaderboard-ws")
	go func() { // keep the observer drained
		for {
			if _, err := lb.tryRead(5 * time.Second); err != nil {
				return
			}
		}
	}()

	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("churn%d", i)
			p := a.joinedPlayer(name)
			for round := 0; round < 3; round++ {
				p.connect()
				p.buzz()
				p.ws.conn.UnderlyingConn().Close()
			}
		}(i)
	}
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.admin("POST", "/auth/reset-buzzers", nil)
			a.admin("PUT", "/auth/player", url.Values{"name": {"churn0"}, "action": {"update"}, "amount": {"1"}})
		}()
	}
	wg.Wait()

	// the server is still healthy
	if res := a.newClient().get("/health"); res.Code != 200 {
		t.Errorf("health after churn: %d", res.Code)
	}
}

func TestServerPingsAfterVerification(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the server's 15s ping interval")
	}
	a := newApp(t)
	p := a.joinedPlayer("Ping")
	p.ws = a.dial("/buzz", p.client.cookies())

	pinged := make(chan struct{}, 1)
	p.ws.conn.SetPingHandler(func(string) error {
		select {
		case pinged <- struct{}{}:
		default:
		}
		return nil
	})
	p.ws.send("", p.url)
	go func() {
		for {
			if _, err := p.ws.tryRead(30 * time.Second); err != nil {
				return
			}
		}
	}()

	select {
	case <-pinged:
	case <-time.After(20 * time.Second):
		t.Fatal("no ping from the server within 20s (interval is 15s)")
	}
}

func TestObserverSocketsGetPings(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the server's 15s ping interval")
	}
	a := newApp(t)
	for _, path := range []string{"/leaderboard-ws", "/buzzed-in-ws", "/players-ws"} {
		path := path
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			w := a.dial(path, nil)
			pinged := make(chan struct{}, 1)
			w.conn.SetPingHandler(func(string) error {
				select {
				case pinged <- struct{}{}:
				default:
				}
				return nil
			})
			go func() {
				for {
					if _, err := w.tryRead(30 * time.Second); err != nil {
						return
					}
				}
			}()
			select {
			case <-pinged:
			case <-time.After(20 * time.Second):
				t.Fatal("no ping within 20s")
			}
		})
	}
}

// names that could break html, urls or the websocket handshake never become players
func TestMarkupAndPunctuationNamesAreRejected(t *testing.T) {
	a := newApp(t)
	for _, name := range []string{"<b>x</b>", "a/b", "a+b", `a"b`} {
		res := a.newClient().join(name)
		if !strings.Contains(res.Body, "name can only contain") {
			t.Errorf("join(%q) = %q, want a validation error", name, res.Body)
		}
	}
	if n := len(shared.PlayerStore.AllPlayers()); n != 0 {
		t.Errorf("%d players were created from invalid names", n)
	}
}

// a name with a space survives the whole round trip: join, play page, websocket verification
func TestNameWithSpaceWorksEndToEnd(t *testing.T) {
	a := newApp(t)
	bi, _ := a.observer("/buzzed-in-ws")
	p := a.connectedPlayer("Mary Ann")
	p.buzz()
	bi.readUntil("Mary Ann", 2*time.Second, has("Mary Ann"))
}
