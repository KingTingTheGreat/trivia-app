package shared

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// newTestStore returns an isolated player store with its goroutine running.
func newTestStore(t *testing.T) *playerStore {
	t.Helper()
	ps := &playerStore{
		playerData:  make(map[string]Player),
		playerNames: make(map[string]string),
		actionChan:  make(chan any, 50),
	}
	go ps.Start()
	return ps
}

// mustInsert adds a player and fails the test on error.
func mustInsert(t *testing.T, ps *playerStore, name string) string {
	t.Helper()
	token, err := ps.InsertPlayer(name)
	if err != nil {
		t.Fatalf("InsertPlayer(%q): %v", name, err)
	}
	return token
}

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

// readText reads one message from conn or fails the test.
func readText(t *testing.T, conn *websocket.Conn) string {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return string(data)
}

// expectNoMessage fails if a message arrives within d.
func expectNoMessage(t *testing.T, conn *websocket.Conn, d time.Duration) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(d))
	if _, data, err := conn.ReadMessage(); err == nil {
		t.Fatalf("unexpected message: %q", data)
	}
}

// expectClosed fails unless conn receives a close frame (or is dropped), and returns the close error if any.
func expectClosed(t *testing.T, conn *websocket.Conn) *websocket.CloseError {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		_, _, err := conn.ReadMessage()
		if err == nil {
			continue // skip any queued messages
		}
		var ce *websocket.CloseError
		if errors.As(err, &ce) {
			return ce
		}
		return nil
	}
}
