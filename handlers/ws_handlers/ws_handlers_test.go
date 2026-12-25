package ws_handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
	"trivia-app/handlers"
	"trivia-app/shared"

	"github.com/gorilla/websocket"
)

// the player store and the broadcast loops are process-wide singletons, so they
// are started once for the whole package.
func TestMain(m *testing.M) {
	go shared.PlayerStore.Start()
	go BroadcastLeaderboard()
	go BroadcastBuzzedIn()
	go BroadcastPlayerList()
	os.Exit(m.Run())
}

// resetStore empties the player store. ResetGame is queued on the store's action
// channel, so any later store call is guaranteed to see the reset.
func resetStore(t *testing.T) {
	t.Helper()
	shared.PlayerStore.ResetGame()
	t.Cleanup(shared.PlayerStore.ResetGame)
}

func addPlayer(t *testing.T, name string) string {
	t.Helper()
	token, err := shared.PlayerStore.InsertPlayer(name)
	if err != nil {
		t.Fatalf("InsertPlayer(%q): %v", name, err)
	}
	return token
}

func addScore(t *testing.T, token string, diff int) {
	t.Helper()
	if err := shared.PlayerStore.PutPlayer(token, shared.UpdatePlayer{ScoreDiff: &diff}); err != nil {
		t.Fatalf("PutPlayer: %v", err)
	}
}

func buzz(t *testing.T, token, name string) {
	t.Helper()
	if err := shared.PlayerStore.BuzzIn(token, name); err != nil {
		t.Fatalf("BuzzIn(%q): %v", name, err)
	}
}

// pause guarantees distinct time.Now() values between store operations
func pause() { time.Sleep(3 * time.Millisecond) }

func names(rows []TableRow) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Name
	}
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------- parseName

func TestParseName(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "http://localhost:8080/play/alice", "alice"},
		{"percent-encoded space", "http://localhost:8080/play/Bob%20Smith", "Bob Smith"},
		{"encoded slash stays in last segment", "http://localhost:8080/play/a%2Fb", "a/b"},
		{"unicode", "http://localhost:8080/play/caf%C3%A9", "café"},
		{"trailing slash gives empty name", "http://localhost:8080/play/", ""},
		{"bad escape gives empty name", "http://localhost:8080/play/%zz", ""},
		{"truncated escape gives empty name", "http://localhost:8080/play/abc%2", ""},
		{"empty string", "", ""},
		{"no slashes", "alice", "alice"},
		{"plus is a literal plus in a path", "http://localhost:8080/play/a+b", "a+b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseName(tt.in); got != tt.want {
				t.Errorf("parseName(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// a '+' in a path segment is a literal plus, not a space. url.QueryUnescape would
// turn it into a space and the name would never match the player's.
func TestParseName_PlusIsLiteral(t *testing.T) {
	for _, name := range []string{"a+b", "a b", "100%", "x/y"} {
		got := parseName("http://localhost:8080/play/" + url.PathEscape(name))
		if got != name {
			t.Errorf("parseName(PathEscape(%q)) = %q", name, got)
		}
	}
}

// ---------------------------------------------------------------- rankColor

func TestRankColor(t *testing.T) {
	tests := []struct {
		place int
		want  string
	}{
		{1, "#FFD700"},
		{2, "#C0C0C0"},
		{3, "#CD7F32"},
		{4, ""},
		{100, ""},
		{0, ""},
		{-1, ""},
	}
	for _, tt := range tests {
		if got := rankColor(tt.place); got != tt.want {
			t.Errorf("rankColor(%d) = %q, want %q", tt.place, got, tt.want)
		}
	}
}

// ---------------------------------------------------------------- MakeLeaderboard

func TestMakeLeaderboard_Empty(t *testing.T) {
	resetStore(t)
	rows := MakeLeaderboard()
	if len(rows) != 0 {
		t.Fatalf("want no rows, got %v", rows)
	}
	if rows == nil {
		t.Errorf("want a non-nil empty slice")
	}
}

func TestMakeLeaderboard_SortsByScoreDescending(t *testing.T) {
	resetStore(t)
	low := addPlayer(t, "low")
	pause()
	high := addPlayer(t, "high")
	pause()
	mid := addPlayer(t, "mid")
	pause()
	addScore(t, low, 1)
	addScore(t, high, 30)
	addScore(t, mid, 10)

	rows := MakeLeaderboard()
	if got, want := names(rows), []string{"high", "mid", "low"}; !equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	wantData := []string{"30", "10", "1"}
	for i, r := range rows {
		if r.Data != wantData[i] {
			t.Errorf("row %d Data = %q, want %q", i, r.Data, wantData[i])
		}
		if r.DataDesc != "Points" {
			t.Errorf("row %d DataDesc = %q, want Points", i, r.DataDesc)
		}
	}
}

func TestMakeLeaderboard_NegativeScoresSortLast(t *testing.T) {
	resetStore(t)
	neg := addPlayer(t, "neg")
	zero := addPlayer(t, "zero")
	pos := addPlayer(t, "pos")
	addScore(t, neg, -5)
	addScore(t, pos, 5)
	_ = zero

	rows := MakeLeaderboard()
	if got, want := names(rows), []string{"pos", "zero", "neg"}; !equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	if rows[2].Data != "-5" {
		t.Errorf("negative score Data = %q, want -5", rows[2].Data)
	}
}

// ties on score are broken by whoever reached that score first (earliest LastUpdate),
// not by name
func TestMakeLeaderboard_TieBrokenByEarliestUpdate(t *testing.T) {
	resetStore(t)
	zed := addPlayer(t, "zed")
	pause()
	amy := addPlayer(t, "amy")
	pause()
	// zed reaches 10 first even though "amy" sorts first alphabetically
	addScore(t, zed, 10)
	pause()
	addScore(t, amy, 10)

	rows := MakeLeaderboard()
	if got, want := names(rows), []string{"zed", "amy"}; !equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}

	// amy updates again (score stays 10 via +0): her LastUpdate moves later, so zed stays first
	pause()
	addScore(t, amy, 0)
	rows = MakeLeaderboard()
	if got, want := names(rows), []string{"zed", "amy"}; !equal(got, want) {
		t.Fatalf("order after amy re-updates = %v, want %v", got, want)
	}

	// and when zed re-updates, he moves behind amy
	pause()
	addScore(t, zed, 0)
	rows = MakeLeaderboard()
	if got, want := names(rows), []string{"amy", "zed"}; !equal(got, want) {
		t.Fatalf("order after zed re-updates = %v, want %v", got, want)
	}
}

func TestMakeLeaderboard_PlacesIconsAndColors(t *testing.T) {
	resetStore(t)
	for i, n := range []string{"p1", "p2", "p3", "p4", "p5"} {
		tok := addPlayer(t, n)
		addScore(t, tok, 100-i*10)
		pause()
	}

	rows := MakeLeaderboard()
	if len(rows) != 5 {
		t.Fatalf("want 5 rows, got %d", len(rows))
	}
	wantColors := []string{"#FFD700", "#C0C0C0", "#CD7F32", "", ""}
	for i, r := range rows {
		if r.Place != i+1 {
			t.Errorf("row %d Place = %d, want %d", i, r.Place, i+1)
		}
		if wantIcon := i < 3; r.Icon != wantIcon {
			t.Errorf("row %d Icon = %v, want %v", i, r.Icon, wantIcon)
		}
		if r.Color != wantColors[i] {
			t.Errorf("row %d Color = %q, want %q", i, r.Color, wantColors[i])
		}
		if want := "p" + string(rune('1'+i)); r.Name != want {
			t.Errorf("row %d Name = %q, want %q", i, r.Name, want)
		}
	}
}

func TestMakeLeaderboard_KeepsOriginalNameCasing(t *testing.T) {
	resetStore(t)
	addPlayer(t, "MixedCase")
	rows := MakeLeaderboard()
	if len(rows) != 1 || rows[0].Name != "MixedCase" {
		t.Fatalf("rows = %v", rows)
	}
}

// ---------------------------------------------------------------- MakeBuzzedIn

func TestMakeBuzzedIn_Empty(t *testing.T) {
	resetStore(t)
	addPlayer(t, "never-buzzed")
	rows := MakeBuzzedIn()
	if len(rows) != 0 {
		t.Fatalf("players who have not buzzed must be filtered out, got %v", rows)
	}
	if rows == nil {
		t.Errorf("want a non-nil empty slice")
	}
}

func TestMakeBuzzedIn_FiltersAndSortsByBuzzTime(t *testing.T) {
	resetStore(t)
	a := addPlayer(t, "a")
	b := addPlayer(t, "b")
	c := addPlayer(t, "c")
	d := addPlayer(t, "d")
	_ = b

	// give a the highest score to prove that buzz time, not score, decides the order
	addScore(t, a, 50)
	pause()
	buzz(t, c, "c")
	pause()
	buzz(t, d, "d")
	pause()
	buzz(t, a, "a")

	rows := MakeBuzzedIn()
	if got, want := names(rows), []string{"c", "d", "a"}; !equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	for i, r := range rows {
		if r.Place != i+1 {
			t.Errorf("row %d Place = %d, want %d", i, r.Place, i+1)
		}
		if r.DataDesc != "Buzzed In At" {
			t.Errorf("row %d DataDesc = %q", i, r.DataDesc)
		}
		if r.Icon {
			t.Errorf("row %d should not have an icon", i)
		}
		if r.Color != "" {
			t.Errorf("row %d Color = %q, want empty", i, r.Color)
		}
		if _, err := time.Parse("3:04:05.000 PM", r.Data); err != nil {
			t.Errorf("row %d Data = %q does not match format 3:04:05.000 PM: %v", i, r.Data, err)
		}
	}
}

func TestMakeBuzzedIn_TimeFormat(t *testing.T) {
	resetStore(t)
	tok := addPlayer(t, "solo")
	before := time.Now()
	buzz(t, tok, "solo")
	after := time.Now()

	rows := MakeBuzzedIn()
	if len(rows) != 1 {
		t.Fatalf("want 1 row, got %v", rows)
	}
	// the formatted time must be one of the (ms-truncated) instants between before and after
	p, ok := shared.PlayerStore.GetPlayer(tok)
	if !ok {
		t.Fatal("player missing")
	}
	if p.BuzzedIn.Before(before) || p.BuzzedIn.After(after) {
		t.Fatalf("BuzzedIn %v not within [%v, %v]", p.BuzzedIn, before, after)
	}
	if want := p.BuzzedIn.Format("3:04:05.000 PM"); rows[0].Data != want {
		t.Errorf("Data = %q, want %q", rows[0].Data, want)
	}
	if !strings.HasSuffix(rows[0].Data, "AM") && !strings.HasSuffix(rows[0].Data, "PM") {
		t.Errorf("Data = %q should end with AM/PM", rows[0].Data)
	}
}

func TestMakeBuzzedIn_ResetBuzzersClearsList(t *testing.T) {
	resetStore(t)
	tok := addPlayer(t, "solo")
	buzz(t, tok, "solo")
	if n := len(MakeBuzzedIn()); n != 1 {
		t.Fatalf("want 1 buzzed in, got %d", n)
	}
	shared.PlayerStore.ResetBuzzers()
	if n := len(MakeBuzzedIn()); n != 0 {
		t.Fatalf("want 0 buzzed in after reset, got %d", n)
	}
}

// ---------------------------------------------------------------- AllPlayerNames

func TestAllPlayerNames(t *testing.T) {
	resetStore(t)
	if got := AllPlayerNames(); len(got) != 0 {
		t.Fatalf("want no names, got %v", got)
	}

	addPlayer(t, "Charlie")
	addPlayer(t, "alice")
	addPlayer(t, "Bob Smith")

	got := AllPlayerNames()
	sort.Strings(got)
	want := []string{"Bob Smith", "Charlie", "alice"}
	if !equal(got, want) {
		t.Fatalf("names = %v, want %v", got, want)
	}
}

// ---------------------------------------------------------------- rendering

func TestRenderLeaderboard_Empty(t *testing.T) {
	resetStore(t)
	var sb strings.Builder
	renderLeaderboard(&sb)
	out := sb.String()
	for _, want := range []string{`id="leaderboard-table"`, "No players yet", "Players will appear here once they join"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestRenderLeaderboard_WithPlayers(t *testing.T) {
	resetStore(t)
	a := addPlayer(t, "alice")
	b := addPlayer(t, "bob")
	addScore(t, a, 7)
	addScore(t, b, 42)

	var sb strings.Builder
	renderLeaderboard(&sb)
	out := sb.String()
	for _, want := range []string{"alice", "bob", "42", "Points", `id="leaderboard-body"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q", want)
		}
	}
	if strings.Contains(out, "Players will appear here") {
		t.Errorf("empty-state message must not appear when there are players")
	}
	if strings.Index(out, "bob") > strings.Index(out, "alice") {
		t.Errorf("bob (42) should be rendered before alice (7)")
	}
}

func TestRenderBuzzedIn(t *testing.T) {
	resetStore(t)

	var sb strings.Builder
	renderBuzzedIn(&sb)
	out := sb.String()
	for _, want := range []string{`id="buzzed-in-table"`, "Players will appear here once they buzz in"} {
		if !strings.Contains(out, want) {
			t.Errorf("empty output missing %q", want)
		}
	}

	tok := addPlayer(t, "alice")
	addPlayer(t, "bystander")
	buzz(t, tok, "alice")

	sb.Reset()
	renderBuzzedIn(&sb)
	out = sb.String()
	for _, want := range []string{"alice", "Buzzed In At", `id="buzzed-in-body"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q", want)
		}
	}
	if strings.Contains(out, "bystander") {
		t.Errorf("player who did not buzz in must not be rendered")
	}
	if strings.Contains(out, "Players will appear here") {
		t.Errorf("empty-state message must not appear once someone buzzed in")
	}
}

// ---------------------------------------------------------------- websocket helpers

// wsServer serves the three data-retrieval websocket handlers.
func wsServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/leaderboard-ws", LeaderboardWS)
	mux.HandleFunc("/buzzed-in-ws", BuzzedInWS)
	mux.HandleFunc("/players-ws", PlayerListWS)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// dial connects with a Host header that passes shared.Upgrader's origin check
func dial(t *testing.T, srv *httptest.Server, path string) *websocket.Conn {
	t.Helper()
	u := "ws" + strings.TrimPrefix(srv.URL, "http") + path
	hdr := http.Header{}
	hdr.Set("Host", "localhost:8080")
	conn, resp, err := websocket.DefaultDialer.Dial(u, hdr)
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

func readMsg(t *testing.T, conn *websocket.Conn, timeout time.Duration) (string, error) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(timeout))
	_, p, err := conn.ReadMessage()
	return string(p), err
}

// readUntil reads messages until one contains substr. Other messages are ignored,
// since broadcasts triggered by earlier tests can still be in flight.
func readUntil(t *testing.T, conn *websocket.Conn, substr string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("timed out waiting for a message containing %q", substr)
		}
		msg, err := readMsg(t, conn, remaining)
		if err != nil {
			t.Fatalf("reading while waiting for %q: %v", substr, err)
		}
		if strings.Contains(msg, substr) {
			return msg
		}
	}
}

// countMessages counts messages received within window
func countMessages(conn *websocket.Conn, window time.Duration) int {
	end := time.Now().Add(window)
	n := 0
	for {
		remaining := time.Until(end)
		if remaining <= 0 {
			return n
		}
		conn.SetReadDeadline(time.Now().Add(remaining))
		if _, _, err := conn.ReadMessage(); err != nil {
			return n
		}
		n++
	}
}

// quiet waits for in-flight broadcasts from earlier tests to finish
func quiet() { time.Sleep(150 * time.Millisecond) }

// ---------------------------------------------------------------- websocket handlers

func TestLeaderboardWS_SendsInitialState(t *testing.T) {
	resetStore(t)
	srv := wsServer(t)

	conn := dial(t, srv, "/leaderboard-ws")
	msg, err := readMsg(t, conn, 2*time.Second)
	if err != nil {
		t.Fatalf("no initial message: %v", err)
	}
	if !strings.Contains(msg, "Players will appear here once they join") {
		t.Errorf("initial state should be the empty leaderboard, got:\n%s", msg)
	}
}

func TestLeaderboardWS_InitialStateReflectsExistingPlayers(t *testing.T) {
	resetStore(t)
	tok := addPlayer(t, "alice")
	addScore(t, tok, 12)
	srv := wsServer(t)

	conn := dial(t, srv, "/leaderboard-ws")
	msg, err := readMsg(t, conn, 2*time.Second)
	if err != nil {
		t.Fatalf("no initial message: %v", err)
	}
	if !strings.Contains(msg, "alice") || !strings.Contains(msg, "12") {
		t.Errorf("initial state should include existing players, got:\n%s", msg)
	}
}

func TestLeaderboardWS_BroadcastsOnSignal(t *testing.T) {
	resetStore(t)
	quiet()
	srv := wsServer(t)
	c1 := dial(t, srv, "/leaderboard-ws")
	c2 := dial(t, srv, "/leaderboard-ws")
	readUntil(t, c1, "leaderboard-table", 2*time.Second)
	readUntil(t, c2, "leaderboard-table", 2*time.Second)

	tok := addPlayer(t, "newcomer")
	addScore(t, tok, 9)
	shared.LeaderboardChan <- true

	// every connected client gets the broadcast
	for i, c := range []*websocket.Conn{c1, c2} {
		msg := readUntil(t, c, "newcomer", 3*time.Second)
		if !strings.Contains(msg, "9") {
			t.Errorf("client %d: broadcast missing score:\n%s", i+1, msg)
		}
	}
}

func TestLeaderboardWS_BurstOfSignalsIsCoalesced(t *testing.T) {
	resetStore(t)
	quiet()
	srv := wsServer(t)
	conn := dial(t, srv, "/leaderboard-ws")
	readUntil(t, conn, "leaderboard-table", 2*time.Second)

	addPlayer(t, "burst")
	for i := 0; i < 10; i++ {
		shared.LeaderboardChan <- true
	}

	got := countMessages(conn, 600*time.Millisecond)
	if got < 1 {
		t.Fatalf("expected at least one broadcast for the burst, got %d", got)
	}
	if got > 3 {
		t.Errorf("10 signals in a burst should coalesce to far fewer broadcasts, got %d", got)
	}
}

func TestLeaderboardWS_SeparateBurstsBroadcastSeparately(t *testing.T) {
	resetStore(t)
	quiet()
	srv := wsServer(t)
	conn := dial(t, srv, "/leaderboard-ws")
	readUntil(t, conn, "leaderboard-table", 2*time.Second)

	addPlayer(t, "first")
	shared.LeaderboardChan <- true
	readUntil(t, conn, "first", 2*time.Second)

	// a signal after the first broadcast is not swallowed
	addPlayer(t, "second")
	shared.LeaderboardChan <- true
	readUntil(t, conn, "second", 2*time.Second)
}

func TestBuzzedInWS_InitialStateAndBroadcast(t *testing.T) {
	resetStore(t)
	quiet()
	srv := wsServer(t)

	conn := dial(t, srv, "/buzzed-in-ws")
	msg, err := readMsg(t, conn, 2*time.Second)
	if err != nil {
		t.Fatalf("no initial message: %v", err)
	}
	if !strings.Contains(msg, "Players will appear here once they buzz in") {
		t.Errorf("initial state should be the empty buzzed-in table, got:\n%s", msg)
	}

	tok := addPlayer(t, "buzzer")
	buzz(t, tok, "buzzer")
	shared.BuzzedInChan <- true
	msg = readUntil(t, conn, "buzzer", 2*time.Second)
	if !strings.Contains(msg, "Buzzed In At") {
		t.Errorf("broadcast should be the buzzed-in table:\n%s", msg)
	}
}

// buzz-ins are time sensitive, so unlike the leaderboard they are not debounced
func TestBuzzedInWS_EachSignalBroadcasts(t *testing.T) {
	resetStore(t)
	quiet()
	srv := wsServer(t)
	conn := dial(t, srv, "/buzzed-in-ws")
	readUntil(t, conn, "buzzed-in-table", 2*time.Second)

	for i := 0; i < 3; i++ {
		shared.BuzzedInChan <- true
	}
	if got := countMessages(conn, 500*time.Millisecond); got != 3 {
		t.Errorf("want 3 broadcasts for 3 signals, got %d", got)
	}
}

// each broadcast must contain only the current table, not previous renders appended
func TestBroadcastsDoNotAccumulate(t *testing.T) {
	resetStore(t)
	quiet()
	srv := wsServer(t)

	for _, tc := range []struct {
		path   string
		marker string
		sig    chan<- bool
	}{
		{"/leaderboard-ws", `id="leaderboard-table"`, shared.LeaderboardChan},
		{"/buzzed-in-ws", `id="buzzed-in-table"`, shared.BuzzedInChan},
		{"/players-ws", `id="playerlist-dropdown"`, shared.PlayerListChan},
	} {
		t.Run(tc.path, func(t *testing.T) {
			conn := dial(t, srv, tc.path)
			readUntil(t, conn, tc.marker, 2*time.Second)
			for i := 0; i < 3; i++ {
				tc.sig <- true
				msg := readUntil(t, conn, tc.marker, 2*time.Second)
				if n := strings.Count(msg, tc.marker); n != 1 {
					t.Fatalf("broadcast %d contains %d copies of %s, want 1", i+1, n, tc.marker)
				}
				time.Sleep(80 * time.Millisecond) // let the debounce window pass
			}
		})
	}
}

func TestPlayerListWS_InitialStateAndBroadcast(t *testing.T) {
	resetStore(t)
	quiet()
	addPlayer(t, "existing")
	srv := wsServer(t)

	conn := dial(t, srv, "/players-ws")
	msg, err := readMsg(t, conn, 2*time.Second)
	if err != nil {
		t.Fatalf("no initial message: %v", err)
	}
	for _, want := range []string{"[Select Player]", `<option value="existing">`} {
		if !strings.Contains(msg, want) {
			t.Errorf("initial state missing %q:\n%s", want, msg)
		}
	}

	addPlayer(t, "joiner")
	shared.PlayerListChan <- true
	msg = readUntil(t, conn, "joiner", 2*time.Second)
	if !strings.Contains(msg, `<option value="existing">`) {
		t.Errorf("broadcast should list all players:\n%s", msg)
	}
}

func TestPlayerListWS_BurstIsCoalesced(t *testing.T) {
	resetStore(t)
	quiet()
	srv := wsServer(t)
	conn := dial(t, srv, "/players-ws")
	readUntil(t, conn, "[Select Player]", 2*time.Second)

	for i := 0; i < 10; i++ {
		shared.PlayerListChan <- true
	}
	got := countMessages(conn, 600*time.Millisecond)
	if got < 1 || got > 3 {
		t.Errorf("want 1-3 broadcasts for a burst of 10 signals, got %d", got)
	}
}

func TestBroadcast_ClosedClientDoesNotBreakOthers(t *testing.T) {
	resetStore(t)
	quiet()
	srv := wsServer(t)
	gone := dial(t, srv, "/leaderboard-ws")
	stay := dial(t, srv, "/leaderboard-ws")
	readUntil(t, gone, "leaderboard-table", 2*time.Second)
	readUntil(t, stay, "leaderboard-table", 2*time.Second)

	gone.Close()
	time.Sleep(100 * time.Millisecond)

	addPlayer(t, "after-close")
	shared.LeaderboardChan <- true
	readUntil(t, stay, "after-close", 2*time.Second)
}

func TestWebsocketHandlers_RejectForeignHost(t *testing.T) {
	resetStore(t)
	srv := wsServer(t)
	u := "ws" + strings.TrimPrefix(srv.URL, "http") + "/leaderboard-ws"

	// the default Host is 127.0.0.1:<random port>, which is not on the allow list
	_, resp, err := websocket.DefaultDialer.Dial(u, nil)
	if err == nil {
		t.Fatal("handshake should have been rejected")
	}
	if resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("want 403, got %v (err %v)", resp, err)
	}
}

// names are validated before they get here, but the table must escape them anyway.
func TestTableBodyEscapesNames(t *testing.T) {
	var sb strings.Builder
	handlers.RenderComponent(&sb, "table-body.html", LeaderboardData{
		TableId:   "leaderboard",
		TableData: []TableRow{{Place: 1, Name: "x<y", Data: "1", DataDesc: "Points"}},
	})
	out := sb.String()
	if strings.Contains(out, "x<y") || !strings.Contains(out, "x&lt;y") {
		t.Errorf("name not escaped in:\n%s", out)
	}
}
