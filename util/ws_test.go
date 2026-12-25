package util

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// wsPair returns a connected (server, client) websocket pair.
func wsPair(t *testing.T) (server, client *websocket.Conn) {
	t.Helper()
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	serverCh := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		serverCh <- c
	}))
	t.Cleanup(srv.Close)

	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { client.Close() })

	select {
	case server = <-serverCh:
	case <-time.After(2 * time.Second):
		t.Fatal("server side of the websocket never appeared")
	}
	t.Cleanup(func() { server.Close() })
	return server, client
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func TestParseWSMsg(t *testing.T) {
	t.Run("full message", func(t *testing.T) {
		msg, err := ParseWSMsg([]byte(`{"name":"bob","HEADERS":{"HX-Current-URL":"http://x/play/bob"}}`))
		if err != nil {
			t.Fatal(err)
		}
		if msg.Name != "bob" || msg.Headers.Url != "http://x/play/bob" {
			t.Errorf("msg = %+v", msg)
		}
	})
	t.Run("missing headers", func(t *testing.T) {
		msg, err := ParseWSMsg([]byte(`{"name":"bob"}`))
		if err != nil || msg.Name != "bob" || msg.Headers.Url != "" {
			t.Errorf("msg = %+v, err = %v", msg, err)
		}
	})
	t.Run("empty object", func(t *testing.T) {
		msg, err := ParseWSMsg([]byte(`{}`))
		if err != nil || msg.Name != "" {
			t.Errorf("msg = %+v, err = %v", msg, err)
		}
	})
	t.Run("extra fields ignored", func(t *testing.T) {
		msg, err := ParseWSMsg([]byte(`{"name":"a","HEADERS":{"HX-Request":"true","HX-Current-URL":"u"},"other":1}`))
		if err != nil || msg.Name != "a" || msg.Headers.Url != "u" {
			t.Errorf("msg = %+v, err = %v", msg, err)
		}
	})
	for _, bad := range []string{``, `not json`, `{"name":`, `[1,2]`, `{"name":5}`, "\x1F"} {
		t.Run("invalid "+bad, func(t *testing.T) {
			if _, err := ParseWSMsg([]byte(bad)); err == nil {
				t.Errorf("ParseWSMsg(%q) succeeded, want an error", bad)
			}
		})
	}
}

func TestWriteText(t *testing.T) {
	server, client := wsPair(t)

	if err := WriteText(server, []byte("<div>hello</div>")); err != nil {
		t.Fatalf("WriteText: %v", err)
	}
	client.SetReadDeadline(time.Now().Add(2 * time.Second))
	typ, data, err := client.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	if typ != websocket.TextMessage || string(data) != "<div>hello</div>" {
		t.Errorf("got type %d %q", typ, data)
	}
}

func TestWriteText_ClosedConnErrors(t *testing.T) {
	server, _ := wsPair(t)
	server.Close()
	if err := WriteText(server, []byte("x")); err == nil {
		t.Error("WriteText on a closed conn returned nil")
	}
}

func TestCloseWS(t *testing.T) {
	server, client := wsPair(t)
	CloseWS(server, 4000, "replaced")

	client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, err := client.ReadMessage()
	var ce *websocket.CloseError
	if !errors.As(err, &ce) {
		t.Fatalf("read error = %v, want a close error", err)
	}
	if ce.Code != 4000 || ce.Text != "replaced" {
		t.Errorf("close = %d %q, want 4000 \"replaced\"", ce.Code, ce.Text)
	}
	// the server side is closed afterwards
	if err := WriteText(server, []byte("x")); err == nil {
		t.Error("server conn still writable after CloseWS")
	}
}

func TestCloseWS_Twice(t *testing.T) {
	server, _ := wsPair(t)
	CloseWS(server, websocket.CloseNormalClosure, "a")
	CloseWS(server, websocket.CloseNormalClosure, "b") // must not panic or hang
}

func TestCloseWS_ConcurrentWithWrites(t *testing.T) {
	// WriteControl is documented as safe to call concurrently with writes
	server, client := wsPair(t)
	go func() {
		for {
			client.SetReadDeadline(time.Now().Add(time.Second))
			if _, _, err := client.ReadMessage(); err != nil {
				return
			}
		}
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			if WriteText(server, []byte("x")) != nil {
				return
			}
		}
	}()
	CloseWS(server, websocket.CloseGoingAway, "bye")
	<-done
}

func TestCoalesce(t *testing.T) {
	t.Run("drains queued signals and waits", func(t *testing.T) {
		ch := make(chan bool, 10)
		for i := 0; i < 5; i++ {
			ch <- true
		}
		start := time.Now()
		Coalesce(ch, 40*time.Millisecond)
		if elapsed := time.Since(start); elapsed < 40*time.Millisecond {
			t.Errorf("returned after %v, want at least 40ms", elapsed)
		}
		if len(ch) != 0 {
			t.Errorf("%d signals left on the channel", len(ch))
		}
	})
	t.Run("drains signals that arrive during the wait", func(t *testing.T) {
		ch := make(chan bool, 10)
		go func() {
			for i := 0; i < 5; i++ {
				time.Sleep(5 * time.Millisecond)
				ch <- true
			}
		}()
		Coalesce(ch, 80*time.Millisecond)
		if len(ch) != 0 {
			t.Errorf("%d signals left on the channel", len(ch))
		}
	})
	t.Run("does not consume signals sent after it returns", func(t *testing.T) {
		ch := make(chan bool, 1)
		Coalesce(ch, time.Millisecond)
		ch <- true
		if len(ch) != 1 {
			t.Error("signal sent after Coalesce returned was lost")
		}
	})
	t.Run("empty channel returns promptly", func(t *testing.T) {
		start := time.Now()
		Coalesce(make(chan bool), 10*time.Millisecond)
		if time.Since(start) > time.Second {
			t.Error("Coalesce on an empty channel blocked")
		}
	})
}

func TestBurstCoalescesToOneUpdate(t *testing.T) {
	// models the broadcast loops: for each signal, coalesce, then "broadcast"
	ch := make(chan bool, 100)
	var broadcasts atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range ch {
			Coalesce(ch, 30*time.Millisecond)
			broadcasts.Add(1)
		}
	}()
	for i := 0; i < 20; i++ {
		ch <- true
	}
	time.Sleep(150 * time.Millisecond)
	close(ch)
	<-done
	if got := broadcasts.Load(); got != 1 {
		t.Errorf("burst of 20 signals caused %d broadcasts, want 1", got)
	}
}

func TestHeartbeat_PingsArrive(t *testing.T) {
	server, client := wsPair(t)
	var pings atomic.Int32
	client.SetPingHandler(func(string) error {
		pings.Add(1)
		return client.WriteControl(websocket.PongMessage, nil, time.Now().Add(time.Second))
	})
	go func() {
		for {
			if _, _, err := client.ReadMessage(); err != nil {
				return
			}
		}
	}()
	go func() {
		for {
			if _, _, err := server.ReadMessage(); err != nil {
				return
			}
		}
	}()

	stop := startHeartbeat(server, 20*time.Millisecond, time.Second)
	defer stop()
	time.Sleep(250 * time.Millisecond)
	if n := pings.Load(); n < 5 {
		t.Errorf("client received %d pings in 250ms at a 20ms interval, want at least 5", n)
	}
}

func TestHeartbeat_RespondingClientStaysConnected(t *testing.T) {
	server, client := wsPair(t)
	// client reads in a loop, which makes gorilla answer pings with pongs automatically
	go func() {
		for {
			if _, _, err := client.ReadMessage(); err != nil {
				return
			}
		}
	}()

	stop := startHeartbeat(server, 20*time.Millisecond, 100*time.Millisecond)
	defer stop()

	// a read on the server must survive well past pongWait because pongs keep extending the deadline
	readErr := make(chan error, 1)
	go func() {
		_, _, err := server.ReadMessage()
		readErr <- err
	}()
	select {
	case err := <-readErr:
		t.Fatalf("server read ended after a client that responds to pings: %v", err)
	case <-time.After(500 * time.Millisecond): // 5x pongWait
	}
}

func TestHeartbeat_SilentClientTimesOut(t *testing.T) {
	server, _ := wsPair(t) // the client never reads, so it never answers pings

	stop := startHeartbeat(server, 20*time.Millisecond, 100*time.Millisecond)
	defer stop()

	start := time.Now()
	_, _, err := server.ReadMessage()
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("read succeeded, want a timeout")
	}
	if !isTimeout(err) {
		t.Errorf("read error = %v, want a timeout", err)
	}
	if elapsed < 90*time.Millisecond || elapsed > 2*time.Second {
		t.Errorf("timed out after %v, want about 100ms", elapsed)
	}
}

func TestHeartbeat_StopEndsPings(t *testing.T) {
	server, client := wsPair(t)
	var pings atomic.Int32
	client.SetPingHandler(func(string) error {
		pings.Add(1)
		return nil
	})
	go func() {
		for {
			if _, _, err := client.ReadMessage(); err != nil {
				return
			}
		}
	}()

	stop := startHeartbeat(server, 10*time.Millisecond, time.Minute)
	time.Sleep(100 * time.Millisecond)
	stop()
	time.Sleep(30 * time.Millisecond) // let an in-flight ping land
	after := pings.Load()
	if after == 0 {
		t.Fatal("no pings before stop")
	}
	time.Sleep(150 * time.Millisecond)
	if got := pings.Load(); got != after {
		t.Errorf("pings continued after stop: %d -> %d", after, got)
	}
}

func TestHeartbeat_StopDoesNotCloseConn(t *testing.T) {
	server, client := wsPair(t)
	stop := startHeartbeat(server, 10*time.Millisecond, time.Minute)
	stop()
	if err := WriteText(server, []byte("still open")); err != nil {
		t.Fatalf("conn unusable after stop: %v", err)
	}
	client.SetReadDeadline(time.Now().Add(time.Second))
	if _, data, err := client.ReadMessage(); err != nil || string(data) != "still open" {
		t.Errorf("read = %q, %v", data, err)
	}
}

func TestHeartbeat_PingFailureEndsGoroutine(t *testing.T) {
	server, _ := wsPair(t)
	server.Close()
	stop := startHeartbeat(server, 5*time.Millisecond, time.Minute)
	time.Sleep(50 * time.Millisecond) // goroutine hits a write error and returns
	stop()                            // must not panic or block
}

func TestHandleWebSocket_ClosesWhenClientCloses(t *testing.T) {
	server, client := wsPair(t)
	done := make(chan struct{})
	go func() {
		HandleWebSocket(server)
		close(done)
	}()

	client.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("HandleWebSocket did not return after the client closed")
	}
	// it closed the server conn on the way out
	if err := WriteText(server, []byte("x")); err == nil {
		t.Error("server conn still open after HandleWebSocket returned")
	}
}

func TestHandleWebSocket_IgnoresIncomingMessages(t *testing.T) {
	server, client := wsPair(t)
	done := make(chan struct{})
	go func() {
		HandleWebSocket(server)
		close(done)
	}()

	for _, m := range []string{`{"name":"x"}`, "garbage", "\x1F", ""} {
		if err := client.WriteMessage(websocket.TextMessage, []byte(m)); err != nil {
			t.Fatalf("client write %q: %v", m, err)
		}
	}
	select {
	case <-done:
		t.Fatal("HandleWebSocket returned after receiving ordinary messages")
	case <-time.After(150 * time.Millisecond):
	}

	// the server can still push to the client
	if err := WriteText(server, []byte("push")); err != nil {
		t.Fatal(err)
	}
	client.SetReadDeadline(time.Now().Add(time.Second))
	if _, data, err := client.ReadMessage(); err != nil || string(data) != "push" {
		t.Errorf("read = %q, %v", data, err)
	}
	client.Close()
	<-done
}

func TestHandleWebSocket_ClientDisconnectWithoutCloseFrame(t *testing.T) {
	server, client := wsPair(t)
	done := make(chan struct{})
	go func() {
		HandleWebSocket(server)
		close(done)
	}()
	client.UnderlyingConn().Close() // like a phone losing signal: no close frame
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("HandleWebSocket did not return after the client's TCP connection dropped")
	}
}

func TestSend_DeliversInOrder(t *testing.T) {
	server, client := wsPair(t)
	t.Cleanup(func() { ReleaseConn(server) })
	for i := 0; i < OUTBOX_SIZE; i++ {
		if err := Send(server, []byte(fmt.Sprint(i))); err != nil {
			t.Fatalf("Send %d: %v", i, err)
		}
	}
	client.SetReadDeadline(time.Now().Add(3 * time.Second))
	for i := 0; i < OUTBOX_SIZE; i++ {
		_, b, err := client.ReadMessage()
		if err != nil || string(b) != fmt.Sprint(i) {
			t.Fatalf("message %d = %q, %v", i, b, err)
		}
	}
}

func TestSend_DoesNotBlockOnStalledClientAndReportsFull(t *testing.T) {
	server, _ := wsPair(t) // client never reads
	t.Cleanup(func() { ReleaseConn(server) })
	big := make([]byte, 1<<20)

	start := time.Now()
	var full error
	for i := 0; i < OUTBOX_SIZE*3 && full == nil; i++ {
		full = Send(server, big)
	}
	if full == nil {
		t.Fatal("Send never reported a full queue")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("Send blocked for %v", d)
	}
}

func TestSend_WriteFailureClosesConnAndStopsWriter(t *testing.T) {
	server, _ := wsPair(t)
	server.Close()
	Send(server, []byte("x"))

	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, ok := outboxes.Load(server); !ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("writer goroutine still registered after a failed write")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestReleaseConn_Idempotent(t *testing.T) {
	server, _ := wsPair(t)
	Send(server, []byte("x"))
	ReleaseConn(server)
	ReleaseConn(server)
	ReleaseConn(nil)
}

func TestSend_AfterReleaseFailsWithoutSecondWriter(t *testing.T) {
	server, _ := wsPair(t)
	if err := Send(server, []byte("x")); err != nil {
		t.Fatal(err)
	}
	ReleaseConn(server)
	if err := Send(server, []byte("y")); err == nil {
		t.Error("Send after ReleaseConn succeeded")
	}
}
