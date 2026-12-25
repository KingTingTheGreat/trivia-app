//go:build e2e

package e2e

// TestSoak is a long-running chaos test: 100 players join at once and then spend
// five minutes misbehaving while an admin keeps changing the game underneath them.
// It is opt-in because of its length:
//
//	E2E_SOAK=1 go test -tags e2e -count=1 -timeout 15m -run TestSoak -v ./e2e/
//
// Knobs (all optional):
//
//	E2E_SOAK_DURATION  how long the chaos phase runs, e.g. 30s (default 5m)
//	E2E_SOAK_PLAYERS   number of players (default 100)
//	E2E_SOAK_SEED      random seed, logged on every run so a failure can be replayed
//
// Players (assigned round-robin by kind):
//
//	idle         connects and sits there; must stay connected the whole time (heartbeats)
//	buzzer       buzzes in whenever its button is ready
//	duper        tries to join under other players' names (exact, other case, padded)
//	reconnector  drops its connection (abruptly or politely) and reconnects with its cookie
//	rejoiner     abandons its name, joins as someone new; the old name lingers until the
//	             admin sometimes deletes it
//	chaos        does any of the above at random
//
// The admin adjusts scores, resets buzzers, deletes players, and resets the whole game
// halfway through. Players that get deleted or wiped notice and join again.
//
// Destructive admin actions take a write lock around [request + bookkeeping] and player
// actions that depend on the set of players take the read lock, so the test always knows
// exactly which names exist. That lets it make strict assertions: a duplicate name must
// be rejected, a registered player's reconnect must succeed, and at the end the server's
// leaderboard, dropdown and every connected player's screen must match the test's own
// record of who exists and what everyone's score is.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const (
	soakPingEvery  = 15 * time.Second // the server's heartbeat interval
	soakMaxGap     = 20 * time.Second // longest acceptable silence on the leaderboard feed
	soakMaxMsgSize = 400 << 10        // a broadcast bigger than this means they are accumulating
)

var (
	soakScoreRe  = regexp.MustCompile(`Score: (-?\d+)`)
	soakNameRe   = regexp.MustCompile(`font-medium text-2xl">([^<]*)</p>`)
	soakPointsRe = regexp.MustCompile(`font-bold text-xl">(-?\d+)</p>`)
	soakOptionRe = regexp.MustCompile(`<option value="([^"]*)">`)
	errSoakDup   = errors.New("name already exists")
)

type soakConfig struct {
	duration time.Duration
	players  int
	seed     int64
}

func soakSettings(t *testing.T) soakConfig {
	t.Helper()
	cfg := soakConfig{duration: 5 * time.Minute, players: 100, seed: time.Now().UnixNano()}
	if v := os.Getenv("E2E_SOAK_DURATION"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 10*time.Second {
			t.Fatalf("E2E_SOAK_DURATION=%q: want a duration of at least 10s", v)
		}
		cfg.duration = d
	}
	if v := os.Getenv("E2E_SOAK_PLAYERS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 10 {
			t.Fatalf("E2E_SOAK_PLAYERS=%q: want a number of at least 10", v)
		}
		cfg.players = n
	}
	if v := os.Getenv("E2E_SOAK_SEED"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			t.Fatalf("E2E_SOAK_SEED=%q: want an integer", v)
		}
		cfg.seed = n
	}
	return cfg
}

// ---------------------------------------------------------------- shared state

type soakStats struct {
	joins, recoveries, dupRejected, sessionRecoveries           atomic.Int64
	reconnects, rejoins, buzzes                                 atomic.Int64
	scoreUpdates, scoreClears, buzzerResets, deletes, gameReset atomic.Int64
	adminErrors                                                 atomic.Int64
	secondTabs, frozenDropped                                   atomic.Int64
}

type soakEntry struct {
	p     *soakPlayer
	token string
}

type soak struct {
	t     *testing.T
	cfg   soakConfig
	ctx   context.Context
	start time.Time // when the test began; stamps failure messages
	chaos time.Time // when the chaos phase began; the admin's schedule is relative to this
	tr    *http.Transport

	// gate: player actions that depend on who exists hold the read lock; destructive
	// admin actions (delete, reset game) hold the write lock.
	gate sync.RWMutex

	regMu sync.Mutex
	reg   map[string]soakEntry // name -> who owns it right now

	// admin-owned until the admin goroutine has exited
	expected map[string]int

	failMu    sync.Mutex
	fails     []string
	failCount int

	abandoned chan string
	seq       atomic.Int64
	st        soakStats

	players []*soakPlayer // set before the chaos starts

	// wake is closed after a game reset so every sleeping player acts at once
	wakeMu  sync.Mutex
	wakeCh  chan struct{}
	wakeGen atomic.Int64 // bumped on every wakeAll, so a player that was busy (not sleeping) still notices
	storm   atomic.Int64 // milliseconds it took everyone to rejoin after the reset
}

func (s *soak) wake() <-chan struct{} {
	s.wakeMu.Lock()
	defer s.wakeMu.Unlock()
	return s.wakeCh
}

func (s *soak) wakeAll() {
	s.wakeMu.Lock()
	defer s.wakeMu.Unlock()
	s.wakeGen.Add(1)
	close(s.wakeCh)
	s.wakeCh = make(chan struct{})
}

// watchStorm times how long it takes every player to be registered again after a reset.
func (s *soak) watchStorm() {
	begin := time.Now()
	deadline := begin.Add(45 * time.Second)
	for time.Now().Before(deadline) {
		if s.ctx.Err() != nil {
			return
		}
		missing := 0
		for _, p := range s.players {
			if !p.valid() {
				missing++
			}
		}
		if missing == 0 {
			s.storm.Store(time.Since(begin).Milliseconds())
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	if s.ctx.Err() == nil {
		s.fail("%d players were still not registered 45s after the game reset", len(s.players))
	}
}

func (s *soak) fail(format string, args ...any) {
	msg := fmt.Sprintf("[%6.1fs] ", time.Since(s.start).Seconds()) + fmt.Sprintf(format, args...)
	s.failMu.Lock()
	defer s.failMu.Unlock()
	s.failCount++
	if len(s.fails) < 100 {
		s.fails = append(s.fails, msg)
	}
}

func (s *soak) failList() []string {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	return append([]string(nil), s.fails...)
}

func (s *soak) failures() int {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	return s.failCount
}

func (s *soak) regAdd(name, token string, p *soakPlayer) {
	s.regMu.Lock()
	defer s.regMu.Unlock()
	s.reg[name] = soakEntry{p, token}
}

func (s *soak) regRemove(name string) {
	s.regMu.Lock()
	defer s.regMu.Unlock()
	delete(s.reg, name)
}

func (s *soak) regGet(name string) (soakEntry, bool) {
	s.regMu.Lock()
	defer s.regMu.Unlock()
	e, ok := s.reg[name]
	return e, ok
}

func (s *soak) regNames() []string {
	s.regMu.Lock()
	defer s.regMu.Unlock()
	names := make([]string, 0, len(s.reg))
	for n := range s.reg {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func (s *soak) regPick(r *rand.Rand) (string, bool) {
	names := s.regNames()
	if len(names) == 0 {
		return "", false
	}
	return names[r.Intn(len(names))], true
}

// ---------------------------------------------------------------- http

func (s *soak) newClient() *client {
	jar, _ := cookiejar.New(nil)
	return &client{
		jar: jar,
		http: &http.Client{
			Jar:       jar,
			Transport: s.tr,
			Timeout:   15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// do sends a request and records any 5xx as a failure. It is safe to call from any goroutine.
func (s *soak) do(c *client, method, path string, form url.Values) (int, http.Header, string, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, baseURL+path, body)
	if err != nil {
		return 0, nil, "", err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 500 {
		s.fail("%s %s -> %d: %s", method, path, resp.StatusCode, soakTrunc(string(b)))
	}
	return resp.StatusCode, resp.Header, string(b), nil
}

func (s *soak) admin(method, path string, params url.Values) (int, string, error) {
	q := url.Values{"password": {password}}
	for k, v := range params {
		q[k] = v
	}
	code, _, body, err := s.do(s.newClient(), method, path+"?"+q.Encode(), nil)
	return code, body, err
}

func (s *soak) tryJoin(name string) (*client, string, error) {
	c := s.newClient()
	code, hdr, body, err := s.do(c, "POST", "/player", url.Values{"name": {name}})
	if err != nil {
		return nil, "", err
	}
	switch {
	case code == http.StatusSeeOther && c.token() != "":
		if loc := hdr.Get("Location"); loc != "/play/"+url.PathEscape(name) {
			return nil, "", fmt.Errorf("join %q: redirected to %q", name, loc)
		}
		return c, c.token(), nil
	case strings.Contains(body, "already exists"):
		return nil, "", errSoakDup
	default:
		return nil, "", fmt.Errorf("join %q: status %d, body %q", name, code, soakTrunc(body))
	}
}

func soakTrunc(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		return s[:160] + "..."
	}
	return s
}

// ---------------------------------------------------------------- players

type soakConn struct {
	conn   *websocket.Conn
	since  time.Time
	pings  atomic.Int64
	closed atomic.Bool // the read loop has ended, for whatever reason

	errMu sync.Mutex
	err   error // why the read loop ended
}

func (sc *soakConn) closeError() error {
	sc.errMu.Lock()
	defer sc.errMu.Unlock()
	return sc.err
}

type soakPlayer struct {
	s        *soak
	id       int
	kind     string
	baseName string
	rng      *rand.Rand
	seenWake int64 // only touched by the player's own goroutine

	mu          sync.Mutex
	name, token string
	client      *client
	cur         *soakConn
	gen         int
	dead        bool // the current connection ended without us closing it
	deadErr     error
	ready       bool
	score       int
	scoreKnown  bool
	msgs        int
}

func (p *soakPlayer) label() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return fmt.Sprintf("%s#%d(%s)", p.kind, p.id, p.name)
}

func (p *soakPlayer) identity() (name, token string, c *client) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.name, p.token, p.client
}

// valid reports whether the server should still know this player under their current name.
func (p *soakPlayer) valid() bool {
	name, token, _ := p.identity()
	if token == "" {
		return false
	}
	e, ok := p.s.regGet(name)
	return ok && e.token == token
}

func (p *soakPlayer) sleep(min, max time.Duration) {
	d := min
	if max > min {
		d += time.Duration(p.rng.Int63n(int64(max - min)))
	}
	if gen := p.s.wakeGen.Load(); gen != p.seenWake {
		p.seenWake = gen // a reset happened while this player was busy: skip the nap
		return
	}
	select {
	case <-time.After(d):
	case <-p.s.wake():
		p.seenWake = p.s.wakeGen.Load()
	case <-p.s.ctx.Done():
	}
}

// joinLocked registers a new player under name. The caller holds the read lock.
func (p *soakPlayer) joinLocked(name string) error {
	c, token, err := p.s.tryJoin(name)
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.name, p.token, p.client = name, token, c
	p.mu.Unlock()
	p.s.regAdd(name, token, p)
	p.s.st.joins.Add(1)
	return nil
}

// rejoinLocked starts over after being deleted or wiped: the old name first (names must be
// reusable once they are free), then a fresh one if somebody else has taken it.
func (p *soakPlayer) rejoinLocked() error {
	err := p.joinLocked(p.baseName)
	if errors.Is(err, errSoakDup) {
		err = p.joinLocked(fmt.Sprintf("%s-g%d", p.baseName, p.s.seq.Add(1)))
	}
	return err
}

// dialVerify opens /buzz, sends the verification message and returns the connection with its
// first screen. Nothing is reading from the connection afterwards.
func (p *soakPlayer) dialVerify() (*websocket.Conn, string, error) {
	name, _, c := p.identity()
	conn, resp, err := tryDialWS(c, "/buzz", nil)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		return nil, "", fmt.Errorf("dial: %v (status %d)", err, status)
	}
	if err := conn.WriteMessage(websocket.TextMessage, wsMsg("", playURL(name))); err != nil {
		conn.Close()
		return nil, "", fmt.Errorf("send verification: %v", err)
	}
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		conn.Close()
		return nil, "", fmt.Errorf("waiting for the first screen: %v", err)
	}
	conn.SetReadDeadline(time.Time{})
	first := string(data)
	if !strings.Contains(first, `id="player-data"`) || !soakScoreRe.MatchString(first) {
		conn.Close()
		return nil, "", fmt.Errorf("first message is not a player screen: %q", soakTrunc(first))
	}
	return conn, first, nil
}

// connectLocked connects and starts reading. The caller holds the read lock.
func (p *soakPlayer) connectLocked() error {
	conn, first, err := p.dialVerify()
	if err != nil {
		return err
	}

	sc := &soakConn{conn: conn, since: time.Now()}
	conn.SetPingHandler(func(msg string) error {
		sc.pings.Add(1)
		conn.WriteControl(websocket.PongMessage, []byte(msg), time.Now().Add(time.Second))
		return nil
	})
	p.mu.Lock()
	p.gen++
	gen := p.gen
	p.cur, p.dead, p.deadErr = sc, false, nil
	p.applyScreen(first)
	p.mu.Unlock()
	go p.read(sc, gen)
	return nil
}

func (p *soakPlayer) applyScreen(msg string) {
	p.msgs++
	p.ready = strings.Contains(msg, "BUZZ IN")
	if m := soakScoreRe.FindStringSubmatch(msg); m != nil {
		p.score, _ = strconv.Atoi(m[1])
		p.scoreKnown = true
	}
}

func (p *soakPlayer) read(sc *soakConn, gen int) {
	defer sc.closed.Store(true)
	for {
		_, data, err := sc.conn.ReadMessage()
		if err != nil {
			sc.errMu.Lock()
			sc.err = err
			sc.errMu.Unlock()
		}
		p.mu.Lock()
		if p.gen == gen {
			if err != nil {
				p.dead, p.deadErr = true, err
			} else {
				p.applyScreen(string(data))
			}
		}
		p.mu.Unlock()
		if err != nil {
			return
		}
	}
}

// closeConn ends the connection on purpose, either by dropping the TCP connection or with a close frame.
func (p *soakPlayer) closeConn(abrupt bool) {
	p.mu.Lock()
	sc := p.cur
	p.cur, p.dead, p.deadErr = nil, false, nil
	p.gen++ // stop the old read loop from touching our state
	p.mu.Unlock()
	if sc == nil {
		return
	}
	if abrupt {
		sc.conn.UnderlyingConn().Close()
		return
	}
	sc.conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	sc.conn.Close()
}

func (p *soakPlayer) curConn() *soakConn {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cur
}

// ensure makes the player registered and connected, recovering from whatever happened to them.
func (p *soakPlayer) ensure(ctx context.Context) {
	for ctx.Err() == nil {
		p.mu.Lock()
		connected := p.cur != nil && !p.dead
		wasDead, deadErr := p.dead, p.deadErr
		hadIdentity := p.token != ""
		p.mu.Unlock()
		if connected {
			return
		}

		p.s.gate.RLock()
		if p.valid() {
			if wasDead {
				p.s.fail("%s: websocket closed unexpectedly while the player is still registered: %v", p.label(), deadErr)
				p.closeConn(false)
			}
			err := p.connectLocked()
			p.s.gate.RUnlock()
			if err == nil {
				return
			}
			p.s.fail("%s: could not connect although the player is registered: %v", p.label(), err)
			p.sleepCtx(ctx, time.Second)
			continue
		}

		// deleted, wiped by a game reset, or never joined: start over as a new player
		p.closeConn(false)
		err := p.rejoinLocked()
		p.s.gate.RUnlock()
		if err != nil {
			p.s.fail("%s: could not (re)join: %v", p.label(), err)
			p.sleepCtx(ctx, time.Second)
			continue
		}
		if hadIdentity {
			p.s.st.recoveries.Add(1)
		}
	}
}

func (p *soakPlayer) sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
}

func (p *soakPlayer) run(ready *sync.WaitGroup, begin <-chan struct{}) {
	if p.kind == "frozen" {
		p.runFrozen(ready, begin)
		return
	}
	p.ensure(p.s.ctx)
	ready.Done()
	<-begin

	for p.s.ctx.Err() == nil {
		p.ensure(p.s.ctx)
		kind := p.kind
		if kind == "chaos" {
			kind = []string{"idle", "buzzer", "duper", "reconnector", "rejoiner"}[p.rng.Intn(5)]
		}
		switch kind {
		case "idle":
			p.sleep(time.Second, 3*time.Second)
		case "buzzer":
			p.buzzStep()
			p.sleep(2*time.Second, 8*time.Second)
		case "duper":
			p.dupStep()
			p.sleep(time.Second, 4*time.Second)
		case "reconnector":
			if p.rng.Intn(3) == 0 {
				p.secondTabStep()
			} else {
				p.reconnectStep()
			}
			p.sleep(3*time.Second, 10*time.Second)
		case "rejoiner":
			p.rejoinStep()
			p.sleep(5*time.Second, 15*time.Second)
		}
	}
}

func (p *soakPlayer) buzzStep() {
	p.mu.Lock()
	sc, ready, before := p.cur, p.ready, p.msgs
	name := p.name
	p.mu.Unlock()
	if sc == nil || !ready {
		return
	}
	if err := sc.conn.WriteMessage(websocket.TextMessage, wsMsg(name, playURL(name))); err != nil {
		return // the connection died; ensure() deals with it on the next pass
	}
	p.s.st.buzzes.Add(1)

	// every buzz is answered with a new screen (or one from a concurrent buzzer reset)
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		p.mu.Lock()
		got := p.msgs > before
		gone := p.dead || p.cur != sc // the connection ended: stop waiting, like a person would; ensure() recovers
		p.mu.Unlock()
		if got || gone {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	p.s.gate.RLock()
	defer p.s.gate.RUnlock()
	p.mu.Lock()
	stillThere := p.cur == sc && !p.dead
	p.mu.Unlock()
	if p.valid() && stillThere && p.s.ctx.Err() == nil {
		p.s.fail("%s: buzzed in but the screen never changed", p.label())
	}
}

// dupStep joins under somebody else's name. everything here runs under the read lock, so
// the name is guaranteed to exist for the whole attempt and must be rejected.
func (p *soakPlayer) dupStep() {
	s := p.s
	s.gate.RLock()
	defer s.gate.RUnlock()

	// the same browser joining again as itself recovers its session instead of creating anyone
	if p.rng.Intn(5) == 0 && p.valid() {
		name, token, c := p.identity()
		code, hdr, body, err := s.do(c, "POST", "/player", url.Values{"name": {name}})
		switch {
		case err != nil:
			s.fail("%s: session recovery request failed: %v", p.label(), err)
		case code != http.StatusSeeOther || hdr.Get("Location") != "/play/"+url.PathEscape(name) || c.token() != token:
			s.fail("%s: rejoining as itself was not a session recovery: %d %q (token changed: %v)",
				p.label(), code, soakTrunc(body), c.token() != token)
		default:
			s.st.sessionRecoveries.Add(1)
		}
		return
	}

	target, ok := s.regPick(p.rng)
	if !ok {
		return
	}
	attempt := target
	switch p.rng.Intn(4) {
	case 1:
		attempt = strings.ToUpper(target)
	case 2:
		attempt = "  " + target + " "
	case 3:
		b := []byte(target)
		for i := range b {
			if p.rng.Intn(2) == 0 {
				b[i] = []byte(strings.ToUpper(string(b[i])))[0]
			}
		}
		attempt = string(b)
	}

	c := s.newClient()
	code, _, body, err := s.do(c, "POST", "/player", url.Values{"name": {attempt}})
	switch {
	case err != nil:
		s.fail("%s: duplicate join request failed: %v", p.label(), err)
	case code == http.StatusOK && strings.Contains(body, "already exists") && c.token() == "":
		s.st.dupRejected.Add(1)
	default:
		s.fail("%s: joining as existing player %q (sent %q) was not rejected: status %d, cookie %v, body %q",
			p.label(), target, attempt, code, c.token() != "", soakTrunc(body))
	}
}

func (p *soakPlayer) reconnectStep() {
	_, tokenBefore, _ := p.identity()
	p.closeConn(p.rng.Intn(2) == 0)
	p.sleep(0, 3*time.Second)
	p.ensure(p.s.ctx)
	if _, tokenAfter, _ := p.identity(); tokenAfter == tokenBefore && p.s.ctx.Err() == nil {
		p.s.st.reconnects.Add(1)
	}
}

// secondTabStep opens a second connection while the first is still up, like a player opening the
// page in another tab. The server must hang up on the first one with "replaced" and keep the second.
func (p *soakPlayer) secondTabStep() {
	s := p.s
	s.gate.RLock()
	defer s.gate.RUnlock()
	old := p.curConn()
	if old == nil || !p.valid() {
		return
	}
	if err := p.connectLocked(); err != nil { // swaps p.cur; the old reader is retired by the generation bump
		s.fail("%s: second tab could not connect: %v", p.label(), err)
		return
	}
	deadline := time.Now().Add(6 * time.Second)
	for !old.closed.Load() && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	var ce *websocket.CloseError
	if !old.closed.Load() {
		s.fail("%s: the first tab's websocket was still open 6s after a second tab connected", p.label())
	} else if err := old.closeError(); !errors.As(err, &ce) || ce.Code != 4000 || ce.Text != "replaced" {
		s.fail("%s: the first tab was closed with %v, want 4000 \"replaced\"", p.label(), err)
	} else {
		s.st.secondTabs.Add(1)
	}
}

// runFrozen is a phone that was locked: it connects, then stops reading, so it never answers a
// ping. The server has to drop it, and the player must be able to come back afterwards.
func (p *soakPlayer) runFrozen(ready *sync.WaitGroup, begin <-chan struct{}) {
	s := p.s
	s.gate.RLock()
	err := p.rejoinLocked()
	var conn *websocket.Conn
	if err == nil {
		conn, _, err = p.dialVerify()
	}
	s.gate.RUnlock()
	ready.Done()
	if err != nil {
		s.fail("%s: could not join and connect: %v", p.label(), err)
		return
	}
	defer conn.Close()
	<-begin

	select {
	case <-time.After(40 * time.Second): // the server gives up after 30s of silence
	case <-s.ctx.Done():
		return
	}
	conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				s.fail("%s: the server was still holding a connection that stopped answering pings after 60s", p.label())
			} else {
				s.st.frozenDropped.Add(1)
			}
			break
		}
	}
	conn.Close()

	// the phone wakes up: the player is still registered and has to get back in
	for s.ctx.Err() == nil {
		p.ensure(s.ctx)
		p.sleep(time.Second, 3*time.Second)
	}
}

// rejoinStep walks away from the current name (which stays on the server) and joins as someone new.
func (p *soakPlayer) rejoinStep() {
	s := p.s
	s.gate.RLock()
	defer s.gate.RUnlock()
	if !p.valid() {
		return // ensure() will recover
	}
	oldName, _, _ := p.identity()
	p.closeConn(p.rng.Intn(2) == 0)
	if err := p.joinLocked(fmt.Sprintf("%s-r%d", p.baseName, s.seq.Add(1))); err != nil {
		s.fail("%s: joining under a new name failed: %v", p.label(), err)
		return
	}
	s.st.rejoins.Add(1)
	select {
	case s.abandoned <- oldName:
	default:
	}
}

// ---------------------------------------------------------------- admin

type soakEvent struct {
	at   time.Duration
	what string
	run  func()
}

func (s *soak) adminLoop(rng *rand.Rand, done chan<- struct{}) {
	defer close(done)

	d := s.cfg.duration
	events := []soakEvent{
		{d * 20 / 100, "delete a few", func() { s.deleteSome(rng, 3) }},
		{d * 35 / 100, "delete a few", func() { s.deleteSome(rng, 4) }},
		{d * 50 / 100, "reset game", func() { s.resetGame() }},
		{d * 70 / 100, "delete a few", func() { s.deleteSome(rng, 3) }},
		{d * 90 / 100, "delete a few", func() { s.deleteSome(rng, 2) }},
	}
	buzzerEvery := max(d/20, 3*time.Second)
	nextBuzzerReset := time.Now().Add(buzzerEvery)

	type pending struct {
		at   time.Time
		name string
	}
	var zombies []pending

	for {
		select {
		case <-time.After(time.Second + time.Duration(rng.Int63n(int64(2*time.Second)))):
		case <-s.ctx.Done():
			return
		}

		for len(events) > 0 && time.Since(s.chaos) >= events[0].at {
			events[0].run()
			events = events[1:]
		}

		if time.Now().After(nextBuzzerReset) {
			nextBuzzerReset = time.Now().Add(buzzerEvery)
			if code, body, err := s.admin("POST", "/auth/reset-buzzers", nil); err != nil || code != 200 {
				s.adminFailed("reset buzzers", code, body, err)
			} else {
				s.st.buzzerResets.Add(1)
			}
		}

		// players that walked away from a name leave it behind; sometimes the admin cleans it up
	drain:
		for {
			select {
			case name := <-s.abandoned:
				if rng.Intn(2) == 0 {
					zombies = append(zombies, pending{time.Now().Add(time.Second + time.Duration(rng.Int63n(int64(4*time.Second)))), name})
				}
			default:
				break drain
			}
		}
		for i := 0; i < len(zombies); {
			if time.Now().After(zombies[i].at) {
				s.deleteNames([]string{zombies[i].name})
				zombies = append(zombies[:i], zombies[i+1:]...)
				continue
			}
			i++
		}

		name, ok := s.regPick(rng)
		if !ok {
			continue
		}
		if rng.Intn(10) == 0 {
			if code, body, err := s.admin("PUT", "/auth/player", url.Values{"name": {name}, "action": {"clear"}}); err != nil || code != 200 {
				s.adminFailed("clear score of "+name, code, body, err)
			} else {
				s.expected[name] = 0
				s.st.scoreClears.Add(1)
			}
			continue
		}
		amount := rng.Intn(21) - 5
		if code, body, err := s.admin("PUT", "/auth/player", url.Values{"name": {name}, "action": {"update"}, "amount": {strconv.Itoa(amount)}}); err != nil || code != 200 {
			s.adminFailed("update score of "+name, code, body, err)
		} else {
			s.expected[name] += amount
			s.st.scoreUpdates.Add(1)
		}
	}
}

func (s *soak) adminFailed(what string, code int, body string, err error) {
	s.st.adminErrors.Add(1)
	s.fail("admin: %s failed: status %d, body %q, err %v", what, code, soakTrunc(body), err)
}

// deleteSome removes n players, half of them chosen from names whose owner has since moved on.
func (s *soak) deleteSome(rng *rand.Rand, n int) {
	var zombies, active []string
	for _, name := range s.regNames() {
		e, _ := s.regGet(name)
		if e.p.holds(e.token) {
			if e.p.kind != "frozen" { // they are being asked a specific question; leave them be
				active = append(active, name)
			}
		} else {
			zombies = append(zombies, name)
		}
	}
	rng.Shuffle(len(zombies), func(i, j int) { zombies[i], zombies[j] = zombies[j], zombies[i] })
	rng.Shuffle(len(active), func(i, j int) { active[i], active[j] = active[j], active[i] })

	var picked []string
	for len(picked) < n && (len(zombies) > 0 || len(active) > 0) {
		if len(zombies) > 0 && (len(picked)%2 == 1 || len(active) == 0) {
			picked, zombies = append(picked, zombies[0]), zombies[1:]
		} else if len(active) > 0 {
			picked, active = append(picked, active[0]), active[1:]
		}
	}
	s.deleteNames(picked)
}

// holds reports whether token is the player's current identity.
func (p *soakPlayer) holds(token string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.token == token
}

func (s *soak) deleteNames(names []string) {
	s.gate.Lock()
	var kicked []*soakConn
	for _, name := range names {
		e, ok := s.regGet(name)
		if !ok {
			continue
		}
		var sc *soakConn
		if e.p.holds(e.token) {
			sc = e.p.curConn()
		}
		code, body, err := s.admin("DELETE", "/auth/player", url.Values{"name": {name}})
		if err != nil || code != 200 {
			s.adminFailed("delete "+name, code, body, err)
			continue
		}
		s.regRemove(name)
		delete(s.expected, name)
		s.st.deletes.Add(1)
		if sc != nil {
			kicked = append(kicked, sc)
		}
	}
	s.gate.Unlock()
	s.expectClosed("deleted player", kicked)
}

func (s *soak) resetGame() {
	s.gate.Lock()
	var kicked []*soakConn
	s.regMu.Lock()
	for _, e := range s.reg {
		if e.p.holds(e.token) {
			if sc := e.p.curConn(); sc != nil {
				kicked = append(kicked, sc)
			}
		}
	}
	s.regMu.Unlock()

	code, body, err := s.admin("POST", "/auth/reset-game", nil)
	if err != nil || code != 200 {
		s.adminFailed("reset game", code, body, err)
		s.gate.Unlock()
		return
	}
	s.regMu.Lock()
	s.reg = map[string]soakEntry{}
	s.regMu.Unlock()
	s.expected = map[string]int{}
	s.st.gameReset.Add(1)
	s.gate.Unlock()
	s.wakeAll() // every player finds out at once and rejoins at once
	go s.watchStorm()
	s.expectClosed("player in a reset game", kicked)
}

// expectClosed checks that the server hung up on every one of conns shortly after the admin removed them.
func (s *soak) expectClosed(what string, conns []*soakConn) {
	deadline := time.Now().Add(8 * time.Second)
	for _, sc := range conns {
		for !sc.closed.Load() && time.Now().Before(deadline) {
			time.Sleep(25 * time.Millisecond)
		}
		if !sc.closed.Load() {
			s.fail("%s: websocket still open 8s after removal", what)
		}
	}
}

// ---------------------------------------------------------------- observers

type soakObserver struct {
	name  string
	path  string
	check func(msg string) string

	mu      sync.Mutex
	times   []time.Time
	maxSize int
	conn    *websocket.Conn
}

func (s *soak) startObserver(o *soakObserver) {
	conn, resp, err := tryDialWS(nil, o.path, nil)
	if err != nil {
		s.t.Fatalf("%s observer: dial: %v (resp %v)", o.name, err, resp)
	}
	o.conn = conn
	go func() {
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				if s.ctx.Err() == nil {
					s.fail("%s observer was disconnected: %v", o.name, err)
				}
				return
			}
			msg := string(data)
			o.mu.Lock()
			o.times = append(o.times, time.Now())
			if len(msg) > o.maxSize {
				o.maxSize = len(msg)
			}
			o.mu.Unlock()
			if bad := o.check(msg); bad != "" {
				s.fail("%s observer: %s", o.name, bad)
			}
		}
	}()
}

func (o *soakObserver) maxGap() (gap time.Duration, count int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for i := 1; i < len(o.times); i++ {
		if g := o.times[i].Sub(o.times[i-1]); g > gap {
			gap = g
		}
	}
	return gap, len(o.times)
}

func soakUnique(items []string) string {
	seen := map[string]bool{}
	for _, it := range items {
		if seen[it] {
			return fmt.Sprintf("%q appears twice in one broadcast", it)
		}
		seen[it] = true
	}
	return ""
}

func soakTableCheck(tableID string) func(string) string {
	return func(msg string) string {
		if n := strings.Count(msg, `id="`+tableID+`"`); n != 1 {
			return fmt.Sprintf("broadcast contains %d %s elements (accumulating?)", n, tableID)
		}
		if len(msg) > soakMaxMsgSize {
			return fmt.Sprintf("broadcast is %d bytes", len(msg))
		}
		var names []string
		for _, m := range soakNameRe.FindAllStringSubmatch(msg, -1) {
			names = append(names, m[1])
		}
		return soakUnique(names)
	}
}

// ---------------------------------------------------------------- the test

func TestSoak(t *testing.T) {
	if os.Getenv("E2E_SOAK") == "" {
		t.Skip("long-running soak test: run with E2E_SOAK=1 (E2E_SOAK_DURATION=30s for a quick pass)")
	}
	if skipReason != "" {
		t.Skip(skipReason)
	}
	if setupError != "" {
		t.Fatal(setupError)
	}
	cfg := soakSettings(t)
	if dl, ok := t.Deadline(); ok && time.Until(dl) < cfg.duration+3*time.Minute {
		t.Fatalf("the go test timeout leaves %v but this run needs about %v: pass -timeout 15m",
			time.Until(dl).Round(time.Second), cfg.duration+3*time.Minute)
	}
	t.Logf("soak: %d players for %v, seed %d (replay with E2E_SOAK_SEED=%d)", cfg.players, cfg.duration, cfg.seed, cfg.seed)

	adminDo(t, "POST", "/auth/reset-game", nil)
	t.Cleanup(func() { adminDo(t, "POST", "/auth/reset-game", nil) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &soak{
		t:         t,
		cfg:       cfg,
		ctx:       ctx,
		start:     time.Now(),
		tr:        &http.Transport{MaxIdleConnsPerHost: 64, IdleConnTimeout: 30 * time.Second},
		reg:       map[string]soakEntry{},
		expected:  map[string]int{},
		abandoned: make(chan string, 1000),
		wakeCh:    make(chan struct{}),
	}
	defer s.tr.CloseIdleConnections()
	t.Cleanup(func() {
		if t.Failed() {
			log := serverLog.String()
			if len(log) > 6000 {
				log = "...\n" + log[len(log)-6000:]
			}
			t.Logf("--- end of server output ---\n%s", log)
		}
	})

	// observers: three that read everything, one that connects and never reads
	leaderboard := &soakObserver{name: "leaderboard", path: "/leaderboard-ws", check: soakTableCheck("leaderboard-table")}
	buzzedIn := &soakObserver{name: "buzzed-in", path: "/buzzed-in-ws", check: soakTableCheck("buzzed-in-table")}
	dropdown := &soakObserver{name: "players", path: "/players-ws", check: func(msg string) string {
		if n := strings.Count(msg, "<select"); n != 1 {
			return fmt.Sprintf("broadcast contains %d <select> elements", n)
		}
		var opts []string
		for _, m := range soakOptionRe.FindAllStringSubmatch(msg, -1) {
			opts = append(opts, m[1])
		}
		return soakUnique(opts)
	}}
	for _, o := range []*soakObserver{leaderboard, buzzedIn, dropdown} {
		s.startObserver(o)
	}
	stalled, _, err := tryDialWS(nil, "/leaderboard-ws", nil)
	if err != nil {
		t.Fatalf("stalled observer: %v", err)
	}
	defer stalled.Close() // never read from: the server has to cope with a client that stops listening

	// the players
	kinds := []struct {
		name  string
		share int
	}{{"idle", 25}, {"buzzer", 30}, {"duper", 10}, {"reconnector", 15}, {"rejoiner", 15}, {"chaos", 5}}
	// two of the idle players go silent for good (see runFrozen); that needs more than a minute to play out
	frozen := 0
	if cfg.duration >= 100*time.Second {
		frozen = 2
	}
	players := make([]*soakPlayer, cfg.players)
	var assigned []string
	for _, k := range kinds {
		for i := 0; i < k.share*cfg.players/100; i++ {
			assigned = append(assigned, k.name)
		}
	}
	for len(assigned) < cfg.players {
		assigned = append(assigned, "idle")
	}
	for i := 0; i < frozen; i++ {
		assigned[len(assigned)-1-i] = "frozen"
	}
	for i := range players {
		players[i] = &soakPlayer{
			s:        s,
			id:       i,
			kind:     assigned[i],
			baseName: fmt.Sprintf("soak%03d", i),
			rng:      rand.New(rand.NewSource(cfg.seed + int64(i) + 1)),
		}
	}

	s.players = players

	// everybody joins at once
	var ready, running sync.WaitGroup
	begin := make(chan struct{})
	ready.Add(len(players))
	for _, p := range players {
		running.Add(1)
		go func(p *soakPlayer) {
			defer running.Done()
			p.run(&ready, begin)
		}(p)
	}
	joined := make(chan struct{})
	go func() { ready.Wait(); close(joined) }()
	select {
	case <-joined:
	case <-time.After(60 * time.Second):
		t.Fatalf("only part of the %d players joined within 60s (failures so far: %v)", cfg.players, s.failList())
	}
	if got := len(s.regNames()); got != cfg.players {
		t.Fatalf("%d players registered after the initial rush, want %d (failures: %v)", got, cfg.players, s.failList())
	}
	if got := soakDropdown(t); len(got) != cfg.players {
		t.Fatalf("the server lists %d players after the initial rush, want %d", len(got), cfg.players)
	}
	t.Logf("all %d players joined and connected in %v", cfg.players, time.Since(s.start).Round(time.Millisecond))

	// chaos
	s.chaos = time.Now()
	adminDone := make(chan struct{})
	go s.adminLoop(rand.New(rand.NewSource(cfg.seed)), adminDone)
	close(begin)

	progress := time.NewTicker(30 * time.Second)
	defer progress.Stop()
	end := time.After(cfg.duration)
soaking:
	for {
		select {
		case <-progress.C:
			t.Logf("[%3.0fs] %s", time.Since(s.chaos).Seconds(), s.summary())
		case <-end:
			break soaking
		}
	}
	t.Logf("[%3.0fs] time is up: %s", time.Since(s.chaos).Seconds(), s.summary())

	// stop the chaos and wait for everything to wind down; a goroutine that cannot
	// finish means the server stopped answering
	cancel()
	stopped := make(chan struct{})
	go func() { running.Wait(); <-adminDone; close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(60 * time.Second):
		s.fail("players or the admin were still blocked 60s after the end: the server may have hung")
	}

	s.finalChecks(t, players, leaderboard, buzzedIn, stalled)

	for _, p := range players {
		p.closeConn(false)
	}
	for _, o := range []*soakObserver{leaderboard, buzzedIn, dropdown} {
		o.conn.Close()
	}

	s.failMu.Lock()
	fails, total := append([]string(nil), s.fails...), s.failCount
	s.failMu.Unlock()
	for i, f := range fails {
		if i >= 40 {
			t.Errorf("... and %d more failures", total-i)
			break
		}
		t.Error(f)
	}
}

func (s *soak) summary() string {
	st := &s.st
	return fmt.Sprintf("players=%d joins=%d recoveries=%d buzzes=%d dupRejected=%d sessionRecoveries=%d reconnects=%d rejoins=%d "+
		"scoreUpdates=%d clears=%d buzzerResets=%d deletes=%d gameResets=%d secondTabs=%d frozenDropped=%d adminErrors=%d failures=%d",
		len(s.regNames()), st.joins.Load(), st.recoveries.Load(), st.buzzes.Load(), st.dupRejected.Load(), st.sessionRecoveries.Load(),
		st.reconnects.Load(), st.rejoins.Load(), st.scoreUpdates.Load(), st.scoreClears.Load(), st.buzzerResets.Load(),
		st.deletes.Load(), st.gameReset.Load(), st.secondTabs.Load(), st.frozenDropped.Load(), st.adminErrors.Load(), s.failures())
}

// soakFirstMessage returns the state message the server sends on connecting to path.
func soakFirstMessage(t *testing.T, path string) string {
	t.Helper()
	conn := dialWS(t, nil, path)
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(data)
}

func soakDropdown(t *testing.T) []string {
	var names []string
	for _, m := range soakOptionRe.FindAllStringSubmatch(soakFirstMessage(t, "/players-ws"), -1) {
		if m[1] != "" {
			names = append(names, m[1])
		}
	}
	sort.Strings(names)
	return names
}

// finalChecks compares everything the server reports against the test's own record.
func (s *soak) finalChecks(t *testing.T, players []*soakPlayer, leaderboard, buzzedIn *soakObserver, stalled *websocket.Conn) {
	t.Helper()

	// bring every player back to a connected, registered state so the comparison is like for like
	final, cancelFinal := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancelFinal()
	var wg sync.WaitGroup
	for _, p := range players {
		wg.Add(1)
		go func(p *soakPlayer) {
			defer wg.Done()
			p.ensure(final)
		}(p)
	}
	wg.Wait()
	time.Sleep(3 * time.Second) // let the last screens arrive

	// the server is alive and did not crash
	if code, body, err := s.admin("GET", "/health", nil); err != nil || code != 200 || body != "OK" {
		s.fail("final: /health = %d %q, %v", code, body, err)
	}
	log := serverLog.String()
	for _, bad := range []string{"panic:", "fatal error:", "concurrent map", "DATA RACE", "goroutine "} {
		if strings.Contains(log, bad) {
			s.fail("final: the server's output contains %q", bad)
		}
	}

	// who exists
	want := s.regNames()
	if got := soakDropdown(t); !soakEqual(got, want) {
		s.fail("final: the player dropdown lists %d names, the test expects %d\n  server only: %v\n  test only:   %v",
			len(got), len(want), soakSubtract(got, want), soakSubtract(want, got))
	}

	// the leaderboard: same names, the scores the admin set, in order
	lb := soakFirstMessage(t, "/leaderboard-ws")
	names := soakNameRe.FindAllStringSubmatch(lb, -1)
	points := soakPointsRe.FindAllStringSubmatch(lb, -1)
	if len(names) != len(points) {
		s.fail("final: leaderboard has %d names but %d scores", len(names), len(points))
	} else {
		var lbNames []string
		prev := int(^uint(0) >> 1)
		for i := range names {
			n := names[i][1]
			score, _ := strconv.Atoi(points[i][1])
			lbNames = append(lbNames, n)
			if exp := s.expected[n]; score != exp {
				s.fail("final: leaderboard shows %s on %d, the admin's record is %d", n, score, exp)
			}
			if score > prev {
				s.fail("final: leaderboard is out of order at %s (%d after %d)", n, score, prev)
			}
			prev = score
		}
		sort.Strings(lbNames)
		if !soakEqual(lbNames, want) {
			s.fail("final: the leaderboard lists %d players, the test expects %d", len(lbNames), len(want))
		}
	}

	// buzzed in: only existing players, each once
	bi := soakFirstMessage(t, "/buzzed-in-ws")
	var biNames []string
	for _, m := range soakNameRe.FindAllStringSubmatch(bi, -1) {
		biNames = append(biNames, m[1])
		if _, ok := s.regGet(m[1]); !ok {
			s.fail("final: %s is on the buzzed-in list but does not exist", m[1])
		}
	}
	if msg := soakUnique(biNames); msg != "" {
		s.fail("final: buzzed-in list: %s", msg)
	}

	// every player: connected, showing their real score, and being pinged
	now := time.Now()
	for _, p := range players {
		if !p.valid() {
			s.fail("final: %s is not registered", p.label())
			continue
		}
		name, _, _ := p.identity()
		p.mu.Lock()
		sc, dead, score, known := p.cur, p.dead, p.score, p.scoreKnown
		p.mu.Unlock()
		switch {
		case sc == nil || dead:
			s.fail("final: %s is not connected", p.label())
			continue
		case !known:
			s.fail("final: %s never received a score", p.label())
		case score != s.expected[name]:
			s.fail("final: %s's screen shows %d, the admin's record is %d", p.label(), score, s.expected[name])
		}
		if age := now.Sub(sc.since); age > 45*time.Second {
			if got, min := sc.pings.Load(), int64(age/soakPingEvery)-2; got < min {
				s.fail("final: %s has been connected for %v but only received %d pings (want at least %d)",
					p.label(), age.Round(time.Second), got, min)
			}
		}
	}

	// the observer that never read must have been hung up on: it never answered a ping and could not
	// take the broadcasts. a connection that is still open here would be leaking on the server.
	if s.cfg.duration >= time.Minute {
		stalled.SetReadDeadline(time.Now().Add(20 * time.Second))
		for {
			if _, _, err := stalled.ReadMessage(); err != nil {
				var ne net.Error
				if errors.As(err, &ne) && ne.Timeout() {
					s.fail("final: the server is still holding the observer that never read or answered a ping")
				}
				break
			}
		}
	}

	// the observers saw sane broadcasts and the feed never stalled
	for _, o := range []*soakObserver{leaderboard, buzzedIn} {
		gap, n := o.maxGap()
		t.Logf("%s observer: %d broadcasts, largest %d bytes, longest silence %v", o.name, n, o.maxSize, gap.Round(time.Millisecond))
	}
	if gap, n := leaderboard.maxGap(); s.cfg.duration >= time.Minute && (n < 20 || gap > soakMaxGap) {
		s.fail("final: the leaderboard feed had %d broadcasts with a %v silence (limit %v); a stalled client may be blocking broadcasts",
			n, gap.Round(time.Millisecond), soakMaxGap)
	}

	s.finalBuzzRound(t, players)

	// everything the test set out to exercise actually happened
	t.Logf("final: %s", s.summary())
	if s.cfg.duration >= time.Minute {
		st := &s.st
		for what, n := range map[string]int64{
			"buzzes": st.buzzes.Load(), "rejected duplicate names": st.dupRejected.Load(), "reconnects": st.reconnects.Load(),
			"rejoins": st.rejoins.Load(), "score updates": st.scoreUpdates.Load(), "buzzer resets": st.buzzerResets.Load(),
			"deletes": st.deletes.Load(), "recoveries after a delete or reset": st.recoveries.Load(),
		} {
			if n == 0 {
				s.fail("final: the run never exercised %s", what)
			}
		}
		if st.secondTabs.Load() == 0 {
			s.fail("final: the run never exercised a second tab replacing the first")
		}
		if frozen := int64(0); s.cfg.duration >= 100*time.Second {
			for _, p := range players {
				if p.kind == "frozen" {
					frozen++
				}
			}
			if got := st.frozenDropped.Load(); got != frozen {
				s.fail("final: the server dropped %d of %d players that stopped answering pings", got, frozen)
			}
		}
		if ms := s.storm.Load(); ms == 0 && s.cfg.duration >= 2*time.Minute {
			s.fail("final: nobody measured how long the players took to rejoin after the reset")
		} else if ms > 0 {
			t.Logf("after the game reset every player was registered again within %dms", ms)
		}
		if st.gameReset.Load() != 1 {
			s.fail("final: the game was reset %d times, want exactly 1", st.gameReset.Load())
		}
	}
}

func soakEqual(a, b []string) bool {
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

// soakSubtract returns the items of a that are not in b.
func soakSubtract(a, b []string) []string {
	in := map[string]bool{}
	for _, x := range b {
		in[x] = true
	}
	var out []string
	for _, x := range a {
		if !in[x] {
			out = append(out, x)
		}
	}
	return out
}

var soakTimeRe = regexp.MustCompile(`font-bold text-xl">(\d+:\d\d:\d\d\.\d{3} [AP]M)</p>`)

// finalBuzzRound plays one controlled round with everyone quiet so the buzzed-in list can be
// checked exactly: reset the buzzers, have a chosen set of players buzz one at a time, and expect
// that set, in that order, with matching screens. Everyone else must still be ready.
func (s *soak) finalBuzzRound(t *testing.T, players []*soakPlayer) {
	t.Helper()
	resetAndCheck := func(when string) {
		if code, body, err := s.admin("POST", "/auth/reset-buzzers", nil); err != nil || code != 200 {
			s.adminFailed("reset buzzers "+when, code, body, err)
			return
		}
		time.Sleep(2 * time.Second)
		if names := soakNameRe.FindAllStringSubmatch(soakFirstMessage(t, "/buzzed-in-ws"), -1); len(names) != 0 {
			s.fail("final round: %d players are still listed as buzzed in %s", len(names), when)
		}
		for _, p := range players {
			p.mu.Lock()
			ready := p.ready
			p.mu.Unlock()
			if !ready {
				s.fail("final round: %s is not ready %s", p.label(), when)
			}
		}
	}
	resetAndCheck("after resetting the buzzers")

	rng := rand.New(rand.NewSource(s.cfg.seed + 999))
	n := min(30, len(players))
	var chosen []*soakPlayer
	var order []string
	isChosen := map[*soakPlayer]bool{}
	for _, i := range rng.Perm(len(players))[:n] {
		p := players[i]
		name, _, _ := p.identity()
		p.buzzStep() // waits for the player's own screen to change before returning
		chosen, order = append(chosen, p), append(order, name)
		isChosen[p] = true
		time.Sleep(20 * time.Millisecond) // buzz times are shown to the millisecond
	}

	// the first player buzzing again changes nothing: no new screen, no change to the list
	first := chosen[0]
	first.mu.Lock()
	sc, before := first.cur, first.msgs
	first.mu.Unlock()
	if sc != nil {
		name, _, _ := first.identity()
		sc.conn.WriteMessage(websocket.TextMessage, wsMsg(name, playURL(name)))
	}
	time.Sleep(time.Second)
	first.mu.Lock()
	if first.msgs != before {
		s.fail("final round: %s buzzing a second time produced %d new screens", first.label(), first.msgs-before)
	}
	first.mu.Unlock()

	// the list is exactly the players who buzzed, in the order they did
	bi := soakFirstMessage(t, "/buzzed-in-ws")
	var got []string
	for _, m := range soakNameRe.FindAllStringSubmatch(bi, -1) {
		got = append(got, m[1])
	}
	if !soakEqual(got, order) {
		s.fail("final round: buzzed-in list is\n  %v\nwant\n  %v", got, order)
	}
	var prev time.Time
	for i, m := range soakTimeRe.FindAllStringSubmatch(bi, -1) {
		at, err := time.Parse("3:04:05.000 PM", m[1])
		if err != nil || (i > 0 && at.Before(prev)) {
			s.fail("final round: buzz times are not in order around %q", m[1])
		}
		prev = at
	}

	// screens agree with the list
	for _, p := range players {
		p.mu.Lock()
		ready := p.ready
		p.mu.Unlock()
		if want := !isChosen[p]; ready != want {
			s.fail("final round: %s shows ready=%v, want %v", p.label(), ready, want)
		}
	}

	resetAndCheck("after the second reset")
}
