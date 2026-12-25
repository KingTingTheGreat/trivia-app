//go:build e2e

package e2e

// Races the strict soak test deliberately avoids. TestSoak serializes destructive admin actions
// against player actions so it can make exact assertions. Here nothing is serialized:
//
//   - TestSameNameJoinRace: many clients race to claim the same new name; exactly one may win.
//   - TestChaosRace: players join, connect, buzz, reconnect and open second tabs while several
//     admins delete players, reset buzzers and reset the whole game at the same time. Nobody
//     knows what exists at any moment, so the test asserts invariants only: no server errors, no
//     hangs, no crash, and once things go quiet the server's views agree with each other.
//
// TestChaosRace is opt-in like TestSoak:
//
//	E2E_SOAK=1 go test -tags e2e -count=1 -timeout 15m -run TestChaosRace -v ./e2e/
//
// E2E_SOAK_RACE_DURATION (default 60s), E2E_SOAK_RACE_PLAYERS (default 60) and E2E_SOAK_SEED apply.

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// newRaceEnv builds the shared helpers (http client, failure log) without any of the strict
// bookkeeping TestSoak adds on top.
func newRaceEnv(t *testing.T) (*soak, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	s := &soak{
		t:         t,
		ctx:       ctx,
		start:     time.Now(),
		tr:        &http.Transport{MaxIdleConnsPerHost: 64, IdleConnTimeout: 30 * time.Second},
		reg:       map[string]soakEntry{},
		expected:  map[string]int{},
		abandoned: make(chan string, 1000),
		wakeCh:    make(chan struct{}),
	}
	t.Cleanup(func() {
		cancel()
		s.tr.CloseIdleConnections()
		if t.Failed() {
			log := serverLog.String()
			if len(log) > 6000 {
				log = "...\n" + log[len(log)-6000:]
			}
			t.Logf("--- end of server output ---\n%s", log)
		}
	})
	return s, cancel
}

func requireRaceServer(t *testing.T) {
	t.Helper()
	if skipReason != "" {
		t.Skip(skipReason)
	}
	if setupError != "" {
		t.Fatal(setupError)
	}
	adminDo(t, "POST", "/auth/reset-game", nil)
	t.Cleanup(func() { adminDo(t, "POST", "/auth/reset-game", nil) })
}

// ---------------------------------------------------------------- same-name join race

func TestSameNameJoinRace(t *testing.T) {
	requireRaceServer(t)
	s, _ := newRaceEnv(t)
	s.start = time.Now()

	const racers, rounds = 40, 15
	for round := 0; round < rounds; round++ {
		base := uniqueName("race")
		type result struct {
			attempt string
			c       *client
			code    int
			body    string
			err     error
		}
		results := make([]result, racers)

		var ready, done sync.WaitGroup
		gun := make(chan struct{})
		for i := 0; i < racers; i++ {
			// the same name typed four different ways: they are all the same player name
			attempt := base
			switch i % 4 {
			case 1:
				attempt = strings.ToUpper(base)
			case 2:
				attempt = "  " + base + "  "
			case 3:
				attempt = strings.ToUpper(base[:4]) + base[4:]
			}
			ready.Add(1)
			done.Add(1)
			go func(i int, attempt string) {
				defer done.Done()
				c := s.newClient()
				ready.Done()
				<-gun
				code, _, body, err := s.do(c, "POST", "/player", url.Values{"name": {attempt}})
				results[i] = result{attempt, c, code, body, err}
			}(i, attempt)
		}
		ready.Wait()
		close(gun)
		done.Wait()

		var winners []result
		losers := 0
		for _, r := range results {
			switch {
			case r.err != nil:
				t.Errorf("round %d: request failed: %v", round, r.err)
			case r.code == http.StatusSeeOther && r.c.token() != "":
				winners = append(winners, r)
			case r.code == http.StatusOK && strings.Contains(r.body, "already exists") && r.c.token() == "":
				losers++
			default:
				t.Errorf("round %d: unexpected outcome for %q: %d %q", round, r.attempt, r.code, soakTrunc(r.body))
			}
		}
		if len(winners) != 1 || losers != racers-1 {
			t.Fatalf("round %d: %d clients won the name and %d were rejected, want 1 and %d", round, len(winners), losers, racers-1)
		}

		// the winner owns the name: their cookie works, and the name is listed exactly once
		w := winners[0]
		winnerName := strings.TrimSpace(w.attempt)
		if resp, body := w.c.do(t, "GET", "/player?name="+url.QueryEscape(winnerName), nil); resp.StatusCode != 200 {
			t.Errorf("round %d: the winner's cookie was not accepted: %d %q", round, resp.StatusCode, body)
		}
		listed := 0
		for _, n := range soakDropdown(t) {
			if strings.EqualFold(n, base) {
				listed++
			}
		}
		if listed != 1 {
			t.Errorf("round %d: %q is listed %d times, want 1", round, base, listed)
		}
	}
	if n := s.failures(); n > 0 {
		t.Errorf("%d unexpected server errors: %v", n, s.failList())
	}
}

// ---------------------------------------------------------------- chaos with nothing serialized

type racerStats struct {
	joins, joinLost, connects, connectRefused, buzzes, drops, secondTabs, rejoins, dupTries atomic.Int64
	adminOps, adminGone, deletes, buzzerResets, gameResets                                  atomic.Int64
}

type racer struct {
	s     *soak
	id    int
	rng   *rand.Rand
	known *knownNames

	mu     sync.Mutex
	name   string
	client *client
	conn   *websocket.Conn
	score  int
	scored bool
}

// knownNames is every name any racer has ever tried to claim: the admins' target list.
type knownNames struct {
	mu    sync.Mutex
	names []string
}

func (k *knownNames) add(n string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.names = append(k.names, n)
}

func (k *knownNames) pick(r *rand.Rand) (string, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.names) == 0 {
		return "", false
	}
	return k.names[r.Intn(len(k.names))], true
}

func (r *racer) pause(min, max time.Duration) {
	d := min + time.Duration(r.rng.Int63n(int64(max-min)+1))
	select {
	case <-time.After(d):
	case <-r.s.ctx.Done():
	}
}

// join claims a name. Both a new player and "already taken" are fine; anything else is not.
func (r *racer) join(name string, st *racerStats) {
	c, _, err := r.s.tryJoin(name)
	switch {
	case err == nil:
		r.closeConn(true)
		r.mu.Lock()
		r.name, r.client = name, c
		r.mu.Unlock()
		r.known.add(name)
		st.joins.Add(1)
	case errors.Is(err, errSoakDup):
		st.joinLost.Add(1)
	default:
		if r.s.ctx.Err() == nil {
			r.s.fail("racer %d: joining as %q: %v", r.id, name, err)
		}
	}
}

func (r *racer) closeConn(abrupt bool) {
	r.mu.Lock()
	conn := r.conn
	r.conn = nil
	r.mu.Unlock()
	if conn == nil {
		return
	}
	if abrupt {
		conn.UnderlyingConn().Close()
		return
	}
	conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	conn.Close()
}

// connect opens /buzz as the current identity. Being turned away is fine (the player may have
// just been deleted); a connection that is accepted and then never answers is not.
func (r *racer) connect(st *racerStats, keepOld bool) {
	r.mu.Lock()
	name, c := r.name, r.client
	r.mu.Unlock()
	if c == nil {
		return
	}
	conn, resp, err := tryDialWS(c, "/buzz", nil)
	if err != nil {
		if resp != nil && resp.StatusCode >= 500 {
			r.s.fail("racer %d: /buzz handshake: status %d", r.id, resp.StatusCode)
		}
		st.connectRefused.Add(1)
		return
	}
	if err := conn.WriteMessage(websocket.TextMessage, wsMsg("", playURL(name))); err != nil {
		conn.Close()
		return
	}
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		conn.Close()
		var ne interface{ Timeout() bool }
		if errors.As(err, &ne) && ne.Timeout() && r.s.ctx.Err() == nil {
			r.s.fail("racer %d: no answer to the verification message within 10s", r.id)
		}
		return // closed by a delete or reset while connecting
	}
	conn.SetReadDeadline(time.Time{})
	if first := string(data); !strings.Contains(first, `id="player-data"`) {
		r.s.fail("racer %d: first message is not a player screen: %q", r.id, soakTrunc(first))
	}

	if !keepOld {
		r.closeConn(true)
	}
	r.mu.Lock()
	r.conn = conn
	r.mu.Unlock()
	st.connects.Add(1)
	go r.read(conn, string(data))
}

// read keeps the connection serviced (pings are answered while reading) and remembers the last score.
func (r *racer) read(conn *websocket.Conn, first string) {
	r.note(conn, first)
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		r.note(conn, string(data))
	}
}

func (r *racer) note(conn *websocket.Conn, msg string) {
	m := soakScoreRe.FindStringSubmatch(msg)
	if m == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conn == conn {
		r.score, _ = strconv.Atoi(m[1])
		r.scored = true
	}
}

func (r *racer) run(st *racerStats, wg *sync.WaitGroup) {
	defer wg.Done()
	r.join(fmt.Sprintf("race%03d", r.id), st)
	r.connect(st, false)

	for r.s.ctx.Err() == nil {
		switch op := r.rng.Intn(100); {
		case op < 20: // buzz
			r.mu.Lock()
			conn, name := r.conn, r.name
			r.mu.Unlock()
			if conn != nil {
				conn.WriteMessage(websocket.TextMessage, wsMsg(name, playURL(name)))
				st.buzzes.Add(1)
			}
		case op < 40: // drop and come back
			r.closeConn(r.rng.Intn(2) == 0)
			st.drops.Add(1)
			r.pause(0, 300*time.Millisecond)
			r.connect(st, false)
		case op < 50: // second tab
			r.connect(st, true)
			st.secondTabs.Add(1)
		case op < 62: // walk away and join as somebody new
			r.join(fmt.Sprintf("race%03d-n%d", r.id, r.s.seq.Add(1)), st)
			r.connect(st, false)
			st.rejoins.Add(1)
		case op < 80: // claim somebody else's name
			if name, ok := r.known.pick(r.rng); ok {
				if r.rng.Intn(2) == 0 {
					name = strings.ToUpper(name)
				}
				before := st.joins.Load()
				r.join(name, st)
				st.dupTries.Add(1)
				if st.joins.Load() > before {
					r.connect(st, false) // the name had just been freed: we own it now
				}
			}
		case op < 90: // load the pages and cookie check that a browser would
			r.mu.Lock()
			name, c := r.name, r.client
			r.mu.Unlock()
			if c != nil {
				path := []string{"/play/" + url.PathEscape(name), "/player?name=" + url.QueryEscape(name), "/admin", "/"}[r.rng.Intn(4)]
				if code, _, _, err := r.s.do(c, "GET", path, nil); err != nil {
					r.s.fail("racer %d: GET %s: %v", r.id, path, err)
				} else if code != 200 && code != 303 && code != 400 {
					r.s.fail("racer %d: GET %s -> %d", r.id, path, code)
				}
			}
		default:
			r.connect(st, false)
		}
		r.pause(10*time.Millisecond, 400*time.Millisecond)
	}
}

// adminOp runs one admin request and accepts only success or "that player is gone".
func adminOp(s *soak, st *racerStats, what, method, path string, params url.Values) {
	code, body, err := s.admin(method, path, params)
	st.adminOps.Add(1)
	switch {
	case err != nil:
		if s.ctx.Err() == nil {
			s.fail("admin %s: %v", what, err)
		}
	case code == 200:
	case code == 400 && strings.Contains(body, "player not found"):
		st.adminGone.Add(1)
	default:
		s.fail("admin %s: status %d, body %q", what, code, soakTrunc(body))
	}
}

func adminRacer(s *soak, id int, rng *rand.Rand, known *knownNames, st *racerStats, wg *sync.WaitGroup, resets bool) {
	defer wg.Done()
	nextReset := time.Now().Add(8*time.Second + time.Duration(rng.Int63n(int64(8*time.Second))))
	for s.ctx.Err() == nil {
		switch op := rng.Intn(100); {
		case op < 30:
			if name, ok := known.pick(rng); ok {
				adminOp(s, st, "update "+name, "PUT", "/auth/player", url.Values{"name": {name}, "action": {"update"}, "amount": {strconv.Itoa(rng.Intn(21) - 5)}})
			}
		case op < 38:
			if name, ok := known.pick(rng); ok {
				adminOp(s, st, "clear "+name, "PUT", "/auth/player", url.Values{"name": {name}, "action": {"clear"}})
			}
		case op < 70:
			if name, ok := known.pick(rng); ok {
				adminOp(s, st, "delete "+name, "DELETE", "/auth/player", url.Values{"name": {name}})
				st.deletes.Add(1)
			}
		default:
			adminOp(s, st, "reset buzzers", "POST", "/auth/reset-buzzers", nil)
			st.buzzerResets.Add(1)
		}
		if resets && time.Now().After(nextReset) {
			adminOp(s, st, "reset game", "POST", "/auth/reset-game", nil)
			st.gameResets.Add(1)
			nextReset = time.Now().Add(8*time.Second + time.Duration(rng.Int63n(int64(8*time.Second))))
		}
		select {
		case <-time.After(time.Duration(50+rng.Intn(400)) * time.Millisecond):
		case <-s.ctx.Done():
		}
	}
}

func TestChaosRace(t *testing.T) {
	if os.Getenv("E2E_SOAK") == "" {
		t.Skip("long-running chaos test: run with E2E_SOAK=1 (E2E_SOAK_RACE_DURATION=20s for a quick pass)")
	}
	requireRaceServer(t)

	duration, nPlayers, seed := 60*time.Second, 60, time.Now().UnixNano()
	if v := os.Getenv("E2E_SOAK_RACE_DURATION"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 5*time.Second {
			t.Fatalf("E2E_SOAK_RACE_DURATION=%q: want at least 5s", v)
		}
		duration = d
	}
	if v := os.Getenv("E2E_SOAK_RACE_PLAYERS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 5 {
			t.Fatalf("E2E_SOAK_RACE_PLAYERS=%q: want at least 5", v)
		}
		nPlayers = n
	}
	if v := os.Getenv("E2E_SOAK_SEED"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			t.Fatalf("E2E_SOAK_SEED=%q: want an integer", v)
		}
		seed = n
	}
	t.Logf("chaos: %d players, 3 admins, %v, seed %d (replay with E2E_SOAK_SEED=%d)", nPlayers, duration, seed, seed)

	s, cancel := newRaceEnv(t)
	s.start = time.Now()
	st := &racerStats{}
	known := &knownNames{}

	racers := make([]*racer, nPlayers)
	var wg sync.WaitGroup
	for i := range racers {
		racers[i] = &racer{s: s, id: i, known: known, rng: rand.New(rand.NewSource(seed + int64(i) + 1))}
		wg.Add(1)
		go racers[i].run(st, &wg)
	}
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go adminRacer(s, i, rand.New(rand.NewSource(seed-int64(i)-1)), known, st, &wg, i == 0)
	}

	time.Sleep(duration)
	cancel()
	stopped := make(chan struct{})
	go func() { wg.Wait(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(60 * time.Second):
		s.fail("players or admins were still blocked 60s after the end: the server may have deadlocked")
		<-stopped // the goroutines own http calls that time out after 15s each
	}

	t.Logf("activity: joins=%d lostNameRaces=%d connects=%d refused=%d buzzes=%d drops=%d secondTabs=%d rejoins=%d dupTries=%d | admin ops=%d gone=%d deletes=%d buzzerResets=%d gameResets=%d",
		st.joins.Load(), st.joinLost.Load(), st.connects.Load(), st.connectRefused.Load(), st.buzzes.Load(), st.drops.Load(),
		st.secondTabs.Load(), st.rejoins.Load(), st.dupTries.Load(), st.adminOps.Load(), st.adminGone.Load(), st.deletes.Load(),
		st.buzzerResets.Load(), st.gameResets.Load())

	// let the server drain, then check it is healthy and consistent
	time.Sleep(3 * time.Second)
	if code, body, err := s.admin("GET", "/health", nil); err != nil || code != 200 || body != "OK" {
		s.fail("final: /health = %d %q, %v", code, body, err)
	}
	log := serverLog.String()
	for _, bad := range []string{"panic:", "fatal error:", "concurrent map", "DATA RACE", "goroutine "} {
		if strings.Contains(log, bad) {
			s.fail("final: the server's output contains %q", bad)
		}
	}

	// every player can get back in: a valid cookie reconnects, an invalid one starts over with a new name
	final := s // the requests below do not use its (cancelled) context
	var settle sync.WaitGroup
	for _, r := range racers {
		settle.Add(1)
		go func(r *racer) {
			defer settle.Done()
			r.closeConn(true)
			r.mu.Lock()
			name, c := r.name, r.client
			r.mu.Unlock()
			valid := false
			if c != nil {
				code, _, _, err := final.do(c, "GET", "/player?name="+url.QueryEscape(name), nil)
				valid = err == nil && code == 200
			}
			if !valid {
				fresh := fmt.Sprintf("race%03d-final%d", r.id, final.seq.Add(1))
				c2, _, err := final.tryJoin(fresh)
				if err != nil {
					s.fail("final: racer %d could not start over as %q: %v", r.id, fresh, err)
					return
				}
				r.mu.Lock()
				r.name, r.client = fresh, c2
				r.mu.Unlock()
			}
			r.connect(&racerStats{}, false)
			r.mu.Lock()
			connected := r.conn != nil
			r.mu.Unlock()
			if !connected {
				s.fail("final: racer %d could not connect as %q although the player exists", r.id, r.name)
			}
		}(r)
	}
	settle.Wait()
	time.Sleep(2 * time.Second)

	// the server's views agree with each other
	dropdown := soakDropdown(t)
	lbMsg := soakFirstMessage(t, "/leaderboard-ws")
	lbNames, lbScores := []string{}, map[string]int{}
	names, points := soakNameRe.FindAllStringSubmatch(lbMsg, -1), soakPointsRe.FindAllStringSubmatch(lbMsg, -1)
	if len(names) != len(points) {
		s.fail("final: leaderboard has %d names but %d scores", len(names), len(points))
	}
	for i := range names {
		lbNames = append(lbNames, names[i][1])
		if i < len(points) {
			lbScores[names[i][1]], _ = strconv.Atoi(points[i][1])
		}
	}
	sort.Strings(lbNames)
	if !soakEqual(dropdown, lbNames) {
		s.fail("final: the player dropdown (%d) and the leaderboard (%d) disagree\n  dropdown only:    %v\n  leaderboard only: %v",
			len(dropdown), len(lbNames), soakSubtract(dropdown, lbNames), soakSubtract(lbNames, dropdown))
	}
	if msg := soakUnique(lbNames); msg != "" {
		s.fail("final: leaderboard: %s", msg)
	}
	listed := map[string]bool{}
	for _, n := range dropdown {
		listed[n] = true
	}
	var biNames []string
	for _, m := range soakNameRe.FindAllStringSubmatch(soakFirstMessage(t, "/buzzed-in-ws"), -1) {
		biNames = append(biNames, m[1])
		if !listed[m[1]] {
			s.fail("final: %s is on the buzzed-in list but does not exist", m[1])
		}
	}
	if msg := soakUnique(biNames); msg != "" {
		s.fail("final: buzzed-in list: %s", msg)
	}
	for _, r := range racers {
		r.mu.Lock()
		name, score, scored := r.name, r.score, r.scored
		r.mu.Unlock()
		switch {
		case !listed[name]:
			s.fail("final: racer %d (%s) is connected but missing from the player list", r.id, name)
		case !scored:
			s.fail("final: racer %d (%s) never got a screen", r.id, name)
		case score != lbScores[name]:
			s.fail("final: racer %d (%s) sees %d, the leaderboard says %d", r.id, name, score, lbScores[name])
		}
	}
	for _, r := range racers {
		r.closeConn(false)
	}

	if duration >= 20*time.Second {
		for what, n := range map[string]int64{
			"lost name races": st.joinLost.Load(), "second tabs": st.secondTabs.Load(), "deletes": st.deletes.Load(),
			"game resets": st.gameResets.Load(), "buzzer resets": st.buzzerResets.Load(), "buzzes": st.buzzes.Load(),
		} {
			if n == 0 {
				s.fail("final: the run never exercised %s", what)
			}
		}
	}

	for i, f := range s.failList() {
		if i >= 40 {
			t.Errorf("... and %d more failures", s.failures()-i)
			break
		}
		t.Error(f)
	}
}
