package shared

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
	"trivia-app/util"

	"github.com/gorilla/websocket"
)

func TestInsertPlayer(t *testing.T) {
	ps := newTestStore(t)

	token, err := ps.InsertPlayer("Alice")
	if err != nil {
		t.Fatal(err)
	}
	if token == "" {
		t.Fatal("empty token")
	}

	p, ok := ps.GetPlayer(token)
	if !ok {
		t.Fatal("player not found after insert")
	}
	if p.Name != "Alice" || p.CleanName != "alice" {
		t.Errorf("name = %q clean = %q", p.Name, p.CleanName)
	}
	if p.Score != 0 || !p.ButtonReady || !p.BuzzedIn.IsZero() || p.Websocket != nil {
		t.Errorf("unexpected initial state: %+v", p)
	}
	if !strings.HasPrefix(p.ButtonColor, "bg-") {
		t.Errorf("ButtonColor = %q", p.ButtonColor)
	}
	if p.LastUpdate.IsZero() {
		t.Error("LastUpdate not set")
	}
}

func TestInsertPlayer_Errors(t *testing.T) {
	ps := newTestStore(t)
	mustInsert(t, ps, "Alice")

	tests := []struct {
		name    string
		input   string
		wantErr string
	}{
		{"empty", "", "no player name"},
		{"whitespace only", "   ", "name can only contain"},
		{"invalid char", "bad#name", "name can only contain"},
		{"duplicate exact", "Alice", "already exists"},
		{"duplicate different case", "aLiCe", "already exists"},
		{"duplicate with padding", "  alice  ", "already exists"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token, err := ps.InsertPlayer(tt.input)
			if err == nil {
				t.Fatalf("InsertPlayer(%q) = %q, want error containing %q", tt.input, token, tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantErr)
			}
			if token != "" {
				t.Errorf("token = %q on error, want empty", token)
			}
		})
	}
	if n := len(ps.AllPlayers()); n != 1 {
		t.Errorf("%d players after failed inserts, want 1", n)
	}
}

func TestInsertPlayer_UniqueTokens(t *testing.T) {
	ps := newTestStore(t)
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		token := mustInsert(t, ps, fmt.Sprintf("p%d", i))
		if seen[token] {
			t.Fatalf("duplicate token %q", token)
		}
		seen[token] = true
	}
}

func TestNewToken(t *testing.T) {
	ps := newTestStore(t)
	// token generation reads playerData, which the Start goroutine owns, so
	// exercise it through the store rather than calling newToken directly
	a := mustInsert(t, ps, "a")
	b := mustInsert(t, ps, "b")
	if a == b {
		t.Error("two players got the same token")
	}
	for _, tok := range []string{a, b} {
		if len(tok) != 36 || strings.Count(tok, "-") != 4 {
			t.Errorf("token %q does not look like a UUID", tok)
		}
	}
}

func TestGetPlayer_Unknown(t *testing.T) {
	ps := newTestStore(t)
	if p, ok := ps.GetPlayer("nope"); ok {
		t.Errorf("GetPlayer(unknown) = %+v, true", p)
	}
}

func TestNameToToken(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "Alice")

	for _, name := range []string{"Alice", "alice", "ALICE", "  alice "} {
		got, ok := ps.NameToToken(name)
		if !ok || got != token {
			t.Errorf("NameToToken(%q) = (%q, %v), want (%q, true)", name, got, ok, token)
		}
	}
	if got, ok := ps.NameToToken("bob"); ok || got != "" {
		t.Errorf("NameToToken(bob) = (%q, %v), want (\"\", false)", got, ok)
	}
}

func TestAllPlayers(t *testing.T) {
	ps := newTestStore(t)
	if got := ps.AllPlayers(); len(got) != 0 {
		t.Errorf("empty store returned %d players", len(got))
	}
	names := []string{"a", "b", "c"}
	for _, n := range names {
		mustInsert(t, ps, n)
	}
	got := ps.AllPlayers()
	if len(got) != 3 {
		t.Fatalf("got %d players, want 3", len(got))
	}
	seen := map[string]bool{}
	for _, p := range got {
		seen[p.Name] = true
	}
	for _, n := range names {
		if !seen[n] {
			t.Errorf("player %q missing", n)
		}
	}
}

func TestAllPlayers_ReturnsCopies(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "a")
	all := ps.AllPlayers()
	all[0].Score = 999
	if p, _ := ps.GetPlayer(token); p.Score != 0 {
		t.Errorf("mutating the returned slice changed the store: score = %d", p.Score)
	}
}

func TestBuzzIn(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "Alice")

	before := time.Now()
	if err := ps.BuzzIn(token, "Alice"); err != nil {
		t.Fatal(err)
	}
	p, _ := ps.GetPlayer(token)
	if p.BuzzedIn.IsZero() || p.BuzzedIn.Before(before) {
		t.Errorf("BuzzedIn = %v, want a time at or after %v", p.BuzzedIn, before)
	}
	if p.ButtonReady {
		t.Error("button still ready after buzzing in")
	}
}

func TestBuzzIn_Errors(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "Alice")

	tests := []struct {
		name         string
		token, pname string
	}{
		{"unknown token", "nope", "Alice"},
		{"wrong name", token, "Bob"},
		{"name is case sensitive", token, "alice"},
		{"empty name", token, ""},
		{"empty token", "", "Alice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := ps.BuzzIn(tt.token, tt.pname); err == nil {
				t.Error("BuzzIn succeeded, want an error")
			}
		})
	}
	if p, _ := ps.GetPlayer(token); !p.BuzzedIn.IsZero() || !p.ButtonReady {
		t.Errorf("failed buzz-ins changed the player: %+v", p)
	}
}

func TestBuzzIn_SecondBuzzKeepsFirstTime(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "Alice")
	if err := ps.BuzzIn(token, "Alice"); err != nil {
		t.Fatal(err)
	}
	first, _ := ps.GetPlayer(token)
	time.Sleep(5 * time.Millisecond)
	if err := ps.BuzzIn(token, "Alice"); err == nil || !strings.Contains(err.Error(), "already buzzed in") {
		t.Fatalf("second buzz returned %v, want an \"already buzzed in\" error", err)
	}
	second, _ := ps.GetPlayer(token)
	if !second.BuzzedIn.Equal(first.BuzzedIn) {
		t.Errorf("buzz time moved from %v to %v", first.BuzzedIn, second.BuzzedIn)
	}
}

func TestPutPlayer(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "Alice")
	start, _ := ps.GetPlayer(token)

	add := func(n int) { t.Helper(); ps.PutPlayer(token, UpdatePlayer{ScoreDiff: &n}) }
	add(5)
	add(3)
	add(-2)
	p, _ := ps.GetPlayer(token)
	if p.Score != 6 {
		t.Errorf("score = %d, want 6", p.Score)
	}
	if !p.LastUpdate.After(start.LastUpdate) {
		t.Errorf("LastUpdate did not advance: %v -> %v", start.LastUpdate, p.LastUpdate)
	}

	notReady := false
	if err := ps.PutPlayer(token, UpdatePlayer{ButtonReady: &notReady}); err != nil {
		t.Fatal(err)
	}
	if p, _ = ps.GetPlayer(token); p.ButtonReady {
		t.Error("ButtonReady not updated")
	}
	if p.Score != 6 {
		t.Errorf("score changed to %d by a ButtonReady-only update", p.Score)
	}

	// an empty update only touches LastUpdate
	if err := ps.PutPlayer(token, UpdatePlayer{}); err != nil {
		t.Fatal(err)
	}
	if p2, _ := ps.GetPlayer(token); p2.Score != 6 || p2.ButtonReady {
		t.Errorf("empty update changed state: %+v", p2)
	}
}

func TestPutPlayer_NegativeScore(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "Alice")
	n := -10
	ps.PutPlayer(token, UpdatePlayer{ScoreDiff: &n})
	if p, _ := ps.GetPlayer(token); p.Score != -10 {
		t.Errorf("score = %d, want -10 (scores may go negative)", p.Score)
	}
}

func TestPutPlayer_Unknown(t *testing.T) {
	ps := newTestStore(t)
	n := 1
	if err := ps.PutPlayer("nope", UpdatePlayer{ScoreDiff: &n}); err == nil {
		t.Error("PutPlayer on an unknown token succeeded")
	}
}

func TestZeroPlayer(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "Alice")
	n := 42
	ps.PutPlayer(token, UpdatePlayer{ScoreDiff: &n})
	before, _ := ps.GetPlayer(token)
	time.Sleep(2 * time.Millisecond)

	if err := ps.ZeroPlayer(token); err != nil {
		t.Fatal(err)
	}
	p, _ := ps.GetPlayer(token)
	if p.Score != 0 {
		t.Errorf("score = %d, want 0", p.Score)
	}
	if !p.LastUpdate.After(before.LastUpdate) {
		t.Error("LastUpdate did not advance")
	}
}

func TestZeroPlayer_Unknown(t *testing.T) {
	ps := newTestStore(t)
	if err := ps.ZeroPlayer("nope"); err == nil {
		t.Error("ZeroPlayer on an unknown token succeeded")
	}
}

// ZeroPlayer used to lock a mutex the store goroutine never held, so it raced
// with every other operation. run it concurrently with writers under -race.
func TestZeroPlayer_ConcurrentWithOtherOps(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "Alice")

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(3)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				ps.ZeroPlayer(token)
			}
		}()
		go func() {
			defer wg.Done()
			n := 1
			for j := 0; j < 50; j++ {
				ps.PutPlayer(token, UpdatePlayer{ScoreDiff: &n})
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				ps.AllPlayers()
				ps.GetPlayer(token)
			}
		}()
	}
	wg.Wait()
}

func TestDeletePlayer(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "Alice")

	if err := ps.DeletePlayer(token); err != nil {
		t.Fatal(err)
	}
	if _, ok := ps.GetPlayer(token); ok {
		t.Error("player still present after delete")
	}
	if _, ok := ps.NameToToken("Alice"); ok {
		t.Error("name still mapped after delete")
	}
	// the name can be reused
	if _, err := ps.InsertPlayer("Alice"); err != nil {
		t.Errorf("could not reuse name after delete: %v", err)
	}
	if err := ps.DeletePlayer(token); err == nil {
		t.Error("deleting twice succeeded")
	}
}

func TestDeletePlayer_ClosesWebsocket(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "Alice")
	server, client := wsPair(t)
	if err := ps.SetPlayerWS(token, server, false); err != nil {
		t.Fatal(err)
	}

	if err := ps.DeletePlayer(token); err != nil {
		t.Fatal(err)
	}
	ce := expectClosed(t, client)
	if ce == nil || ce.Code != websocket.CloseNormalClosure {
		t.Errorf("close = %+v, want a normal closure", ce)
	}
}

func TestResetBuzzers(t *testing.T) {
	ps := newTestStore(t)
	a := mustInsert(t, ps, "a")
	b := mustInsert(t, ps, "b")
	c := mustInsert(t, ps, "c")
	ps.BuzzIn(a, "a")
	ps.BuzzIn(b, "b")
	n := 7
	ps.PutPlayer(a, UpdatePlayer{ScoreDiff: &n})

	ps.ResetBuzzers()

	for _, tok := range []string{a, b, c} {
		p, _ := ps.GetPlayer(tok)
		if !p.BuzzedIn.IsZero() || !p.ButtonReady {
			t.Errorf("%s not reset: %+v", p.Name, p)
		}
	}
	if p, _ := ps.GetPlayer(a); p.Score != 7 {
		t.Errorf("score = %d, ResetBuzzers must keep scores", p.Score)
	}
}

func TestResetBuzzers_PushesReadyScreen(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "a")
	server, client := wsPair(t)
	ps.SetPlayerWS(token, server, false)
	ps.BuzzIn(token, "a")

	ps.ResetBuzzers()

	msg := readText(t, client)
	if !strings.Contains(msg, `id="player-data"`) || !strings.Contains(msg, "BUZZ IN") {
		t.Errorf("message = %q, want the ready player screen", msg)
	}
}

func TestResetBuzzers_ClosesBrokenWebsocket(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "a")
	server, client := wsPair(t)
	ps.SetPlayerWS(token, server, false)
	server.Close() // writes will now fail

	ps.ResetBuzzers() // must not panic or hang

	// the store still works and the player is reset
	if p, ok := ps.GetPlayer(token); !ok || !p.ButtonReady {
		t.Errorf("player = %+v, %v", p, ok)
	}
	_ = client
}

func TestResetBuzzers_NoWebsocket(t *testing.T) {
	ps := newTestStore(t)
	mustInsert(t, ps, "a")
	ps.ResetBuzzers() // player without a websocket: must not panic
}

func TestResetGame(t *testing.T) {
	ps := newTestStore(t)
	a := mustInsert(t, ps, "a")
	mustInsert(t, ps, "b")
	server, client := wsPair(t)
	ps.SetPlayerWS(a, server, false)

	ps.ResetGame()

	if n := len(ps.AllPlayers()); n != 0 {
		t.Errorf("%d players after reset", n)
	}
	if _, ok := ps.GetPlayer(a); ok {
		t.Error("old token still valid after reset")
	}
	if _, ok := ps.NameToToken("a"); ok {
		t.Error("names not cleared")
	}
	if ce := expectClosed(t, client); ce == nil || ce.Code != websocket.CloseNormalClosure {
		t.Errorf("close = %+v, want a normal closure", ce)
	}
	if _, err := ps.InsertPlayer("a"); err != nil {
		t.Errorf("could not reuse name after reset: %v", err)
	}
}

func TestSetPlayerWS(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "a")
	server, _ := wsPair(t)

	if err := ps.SetPlayerWS(token, server, false); err != nil {
		t.Fatal(err)
	}
	if p, _ := ps.GetPlayer(token); p.Websocket != server {
		t.Error("websocket not stored")
	}

	// registering the same conn again is a no-op
	if err := ps.SetPlayerWS(token, server, false); err != nil {
		t.Fatal(err)
	}
	if p, _ := ps.GetPlayer(token); p.Websocket != server {
		t.Error("websocket lost after re-registering")
	}
}

func TestSetPlayerWS_UnknownPlayer(t *testing.T) {
	ps := newTestStore(t)
	server, _ := wsPair(t)
	for _, setNil := range []bool{false, true} {
		if err := ps.SetPlayerWS("nope", server, setNil); err == nil {
			t.Errorf("SetPlayerWS(unknown, setNil=%v) succeeded", setNil)
		}
	}
}

func TestSetPlayerWS_ReplacesAndClosesOld(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "a")
	oldServer, oldClient := wsPair(t)
	newServer, newClient := wsPair(t)

	ps.SetPlayerWS(token, oldServer, false)
	ps.SetPlayerWS(token, newServer, false)

	ce := expectClosed(t, oldClient)
	if ce == nil || ce.Code != 4000 || ce.Text != "replaced" {
		t.Errorf("old conn close = %+v, want 4000 \"replaced\"", ce)
	}
	if p, _ := ps.GetPlayer(token); p.Websocket != newServer {
		t.Error("store does not hold the new websocket")
	}
	// the new connection is untouched
	expectNoMessage(t, newClient, 100*time.Millisecond)
}

func TestSetPlayerWS_SetNil(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "a")
	oldServer, _ := wsPair(t)
	newServer, _ := wsPair(t)

	ps.SetPlayerWS(token, oldServer, false)
	ps.SetPlayerWS(token, newServer, false)

	// the old handler's deferred cleanup runs after the replacement; it must not clear the new conn
	ps.SetPlayerWS(token, oldServer, true)
	if p, _ := ps.GetPlayer(token); p.Websocket != newServer {
		t.Fatal("a stale conn's cleanup cleared the current websocket")
	}

	ps.SetPlayerWS(token, newServer, true)
	if p, _ := ps.GetPlayer(token); p.Websocket != nil {
		t.Error("current conn's cleanup did not clear the websocket")
	}
}

func TestSetPlayerWS_ReconnectAfterClear(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "a")
	first, _ := wsPair(t)
	second, secondClient := wsPair(t)

	ps.SetPlayerWS(token, first, false)
	ps.SetPlayerWS(token, first, true) // disconnect
	ps.SetPlayerWS(token, second, false)

	if p, _ := ps.GetPlayer(token); p.Websocket != second {
		t.Error("reconnect did not register the new websocket")
	}
	expectNoMessage(t, secondClient, 50*time.Millisecond)
}

func TestUpdatePlayerScreen(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "a")
	server, client := wsPair(t)
	ps.SetPlayerWS(token, server, false)
	n := 12
	ps.PutPlayer(token, UpdatePlayer{ScoreDiff: &n})

	ps.UpdatePlayerScreen(token)

	msg := readText(t, client)
	if !strings.Contains(msg, "Score: 12") {
		t.Errorf("message = %q, want it to show the score", msg)
	}
	if !strings.Contains(msg, "BUZZ IN") {
		t.Errorf("message = %q, want an enabled buzz button", msg)
	}
}

func TestUpdatePlayerScreen_ShowsWaitAfterBuzz(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "a")
	server, client := wsPair(t)
	ps.SetPlayerWS(token, server, false)
	ps.BuzzIn(token, "a")

	ps.UpdatePlayerScreen(token)

	msg := readText(t, client)
	if !strings.Contains(msg, "Wait") || strings.Contains(msg, "BUZZ IN") {
		t.Errorf("message = %q, want the disabled button", msg)
	}
}

func TestUpdatePlayerScreen_NoWebsocketOrUnknownPlayer(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "a")
	ps.UpdatePlayerScreen(token)  // no websocket: nothing to write, must not panic
	ps.UpdatePlayerScreen("nope") // unknown player: ignored
	// the store goroutine is still alive
	if _, ok := ps.GetPlayer(token); !ok {
		t.Error("store stopped responding")
	}
}

func TestUpdatePlayerScreen_OnlyWritesToThatPlayer(t *testing.T) {
	ps := newTestStore(t)
	a := mustInsert(t, ps, "a")
	b := mustInsert(t, ps, "b")
	aServer, aClient := wsPair(t)
	bServer, bClient := wsPair(t)
	ps.SetPlayerWS(a, aServer, false)
	ps.SetPlayerWS(b, bServer, false)

	ps.UpdatePlayerScreen(a)

	readText(t, aClient)
	expectNoMessage(t, bClient, 100*time.Millisecond)
}

func TestStoreSurvivesBrokenWebsocketOnUpdate(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "a")
	server, _ := wsPair(t)
	ps.SetPlayerWS(token, server, false)
	server.Close()

	ps.UpdatePlayerScreen(token) // write fails; must be logged, not fatal
	if _, ok := ps.GetPlayer(token); !ok {
		t.Error("store stopped responding after a failed write")
	}
}

func TestConcurrentUse(t *testing.T) {
	// hammer the store from many goroutines; run with -race
	ps := newTestStore(t)
	const players = 40

	var wg sync.WaitGroup
	tokens := make([]string, players)
	for i := 0; i < players; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tok, err := ps.InsertPlayer(fmt.Sprintf("player%d", i))
			if err != nil {
				t.Errorf("insert %d: %v", i, err)
				return
			}
			tokens[i] = tok
		}(i)
	}
	wg.Wait()

	for i := 0; i < players; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("player%d", i)
			n := i
			ps.BuzzIn(tokens[i], name)
			ps.PutPlayer(tokens[i], UpdatePlayer{ScoreDiff: &n})
			ps.AllPlayers()
			ps.NameToToken(name)
			ps.UpdatePlayerScreen(tokens[i])
			if i%10 == 0 {
				ps.ResetBuzzers()
			}
		}(i)
	}
	wg.Wait()

	all := ps.AllPlayers()
	if len(all) != players {
		t.Fatalf("%d players, want %d", len(all), players)
	}
	for i, tok := range tokens {
		if p, _ := ps.GetPlayer(tok); p.Score != i {
			t.Errorf("player%d score = %d, want %d", i, p.Score, i)
		}
	}
}

func TestConcurrentDuplicateInsert(t *testing.T) {
	// exactly one of many simultaneous inserts of the same name may win
	ps := newTestStore(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := ps.InsertPlayer("same"); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Errorf("%d inserts of the same name succeeded, want 1", wins)
	}
	if n := len(ps.AllPlayers()); n != 1 {
		t.Errorf("%d players stored, want 1", n)
	}
}

func TestGlobalPlayerStoreInitialized(t *testing.T) {
	if PlayerStore.playerData == nil || PlayerStore.playerNames == nil || PlayerStore.actionChan == nil {
		t.Error("global PlayerStore has uninitialized fields")
	}
}

// a player whose client has stopped reading must not hold up the store goroutine
func TestResetBuzzers_StalledPlayerDoesNotBlockStore(t *testing.T) {
	ps := newTestStore(t)
	stalledToken := mustInsert(t, ps, "stalled")
	liveToken := mustInsert(t, ps, "live")
	stalledServer, _ := wsPair(t) // client never reads
	liveServer, liveClient := wsPair(t)
	ps.SetPlayerWS(stalledToken, stalledServer, false)
	ps.SetPlayerWS(liveToken, liveServer, false)

	// jam the stalled conn: its socket buffers fill and its writer goroutine blocks
	big := make([]byte, 1<<20)
	for i := 0; i < 20; i++ {
		util.Send(stalledServer, big)
	}

	start := time.Now()
	ps.ResetBuzzers()
	ps.GetPlayer(liveToken) // a round trip through the store goroutine
	if d := time.Since(start); d > time.Second {
		t.Errorf("store was busy for %v resetting buzzers with a stalled player", d)
	}

	if got := readText(t, liveClient); !strings.Contains(got, "BUZZ IN") {
		t.Errorf("live player got %q, want a ready buzzer", got)
	}
}

// a client that falls far behind is dropped instead of queueing forever
func TestUpdatePlayerScreen_SlowClientIsDropped(t *testing.T) {
	ps := newTestStore(t)
	token := mustInsert(t, ps, "slow")
	server, client := wsPair(t) // client never reads
	ps.SetPlayerWS(token, server, false)

	big := make([]byte, 1<<20)
	for i := 0; i < util.OUTBOX_SIZE+5; i++ {
		util.Send(server, big)
	}
	for i := 0; i < util.OUTBOX_SIZE+5; i++ {
		ps.UpdatePlayerScreen(token)
	}
	ps.GetPlayer(token)

	// once the queue overflowed the server closed the conn, so reads end in an error
	client.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		if _, _, err := client.ReadMessage(); err != nil {
			if isNetTimeout(err) {
				t.Fatal("slow client was never dropped")
			}
			return
		}
	}
}

func isNetTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
