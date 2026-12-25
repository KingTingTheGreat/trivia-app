package shared

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func connCount(ws *websocketStore) int {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return len(ws.websocketData)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestWebsocketStore_InsertSendsStateFirst(t *testing.T) {
	ws := NewWebsocketStore()
	server, client := wsPair(t)

	ws.InsertConn(server, []byte("initial"))

	if got := readText(t, client); got != "initial" {
		t.Errorf("first message = %q, want the initial state", got)
	}
	if n := connCount(&ws); n != 1 {
		t.Errorf("%d conns stored, want 1", n)
	}
}

func TestWebsocketStore_BroadcastReachesEveryone(t *testing.T) {
	ws := NewWebsocketStore()
	var clients []*websocket.Conn
	for i := 0; i < 5; i++ {
		server, client := wsPair(t)
		ws.InsertConn(server, []byte("state"))
		readText(t, client)
		clients = append(clients, client)
	}

	ws.WriteToAll([]byte("update"))

	for i, c := range clients {
		if got := readText(t, c); got != "update" {
			t.Errorf("client %d got %q", i, got)
		}
	}
}

func TestWebsocketStore_BroadcastOrderPreserved(t *testing.T) {
	ws := NewWebsocketStore()
	server, client := wsPair(t)
	ws.InsertConn(server, []byte("0"))
	for i := 1; i <= 20; i++ {
		ws.WriteToAll([]byte(fmt.Sprint(i)))
	}
	for i := 0; i <= 20; i++ {
		if got := readText(t, client); got != fmt.Sprint(i) {
			t.Fatalf("message %d = %q", i, got)
		}
	}
}

func TestWebsocketStore_BroadcastWithNoConns(t *testing.T) {
	ws := NewWebsocketStore()
	ws.WriteToAll([]byte("nobody listening")) // must not panic or block
}

func TestWebsocketStore_DeleteConn(t *testing.T) {
	ws := NewWebsocketStore()
	server, client := wsPair(t)
	ws.InsertConn(server, []byte("state"))
	readText(t, client)

	ws.DeleteConn(server)
	if n := connCount(&ws); n != 0 {
		t.Errorf("%d conns after delete", n)
	}
	ws.WriteToAll([]byte("update"))
	expectNoMessage(t, client, 100*time.Millisecond)

	ws.DeleteConn(server) // deleting twice is harmless
}

func TestWebsocketStore_DeadConnIsClosedAndOthersStillReceive(t *testing.T) {
	ws := NewWebsocketStore()
	deadServer, _ := wsPair(t)
	liveServer, liveClient := wsPair(t)
	ws.InsertConn(deadServer, []byte("state"))
	ws.InsertConn(liveServer, []byte("state"))
	readText(t, liveClient)

	deadServer.Close() // every write to this one now fails

	ws.WriteToAll([]byte("update"))

	if got := readText(t, liveClient); got != "update" {
		t.Errorf("live client got %q; a dead conn must not block the others", got)
	}
}

// writes are queued, so a dead conn is noticed by its writer goroutine, which closes it; the
// conn's read loop (KeepAlive) then removes it from the store.
func TestWebsocketStore_DeadConnIsRemovedOnceItsReadLoopEnds(t *testing.T) {
	ws := NewWebsocketStore()
	server, _ := wsPair(t)
	server.Close()

	ws.InsertConn(server, []byte("state"))
	ws.KeepAlive(server) // returns at once on a closed conn

	if n := connCount(&ws); n != 0 {
		t.Errorf("dead conn still registered (%d conns)", n)
	}
}

// a client that never reads must not slow broadcasts to everyone else
func TestWebsocketStore_StalledClientDoesNotBlockBroadcast(t *testing.T) {
	ws := NewWebsocketStore()
	stalledServer, _ := wsPair(t) // its client never reads
	liveServer, liveClient := wsPair(t)
	ws.InsertConn(stalledServer, []byte("state"))
	ws.InsertConn(liveServer, []byte("state"))
	readText(t, liveClient)

	got := make(chan string, 200)
	go func() {
		for {
			_, b, err := liveClient.ReadMessage()
			if err != nil {
				return
			}
			got <- string(b)
		}
	}()

	big := make([]byte, 1<<20) // fills the stalled conn's socket buffers quickly
	start := time.Now()
	for i := 0; i < 60; i++ {
		ws.WriteToAll(big)
		time.Sleep(3 * time.Millisecond) // a real client keeps up with a game's pace of updates
	}
	ws.WriteToAll([]byte("last"))
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("broadcasts took %v with a stalled client; they must not wait on it", d)
	}

	deadline := time.After(10 * time.Second)
	for {
		select {
		case m := <-got:
			if m == "last" {
				return
			}
		case <-deadline:
			t.Fatal("live client never received the last broadcast")
		}
	}
}

func TestWebsocketStore_KeepAliveRemovesConnWhenClientLeaves(t *testing.T) {
	ws := NewWebsocketStore()
	server, client := wsPair(t)
	ws.InsertConn(server, []byte("state"))
	readText(t, client)

	done := make(chan struct{})
	go func() {
		ws.KeepAlive(server)
		close(done)
	}()

	client.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("KeepAlive did not return after the client closed")
	}
	if n := connCount(&ws); n != 0 {
		t.Errorf("%d conns left after the client closed", n)
	}
}

func TestWebsocketStore_KeepAliveRemovesConnOnDroppedTCP(t *testing.T) {
	ws := NewWebsocketStore()
	server, client := wsPair(t)
	ws.InsertConn(server, []byte("state"))
	readText(t, client)
	go ws.KeepAlive(server)

	client.UnderlyingConn().Close()

	waitFor(t, "conn to be removed", func() bool { return connCount(&ws) == 0 })
}

func TestWebsocketStore_KeepAliveKeepsServingBroadcasts(t *testing.T) {
	ws := NewWebsocketStore()
	server, client := wsPair(t)
	ws.InsertConn(server, []byte("state"))
	readText(t, client)
	go ws.KeepAlive(server)

	for i := 0; i < 3; i++ {
		ws.WriteToAll([]byte(fmt.Sprint("update", i)))
		if got := readText(t, client); got != fmt.Sprint("update", i) {
			t.Errorf("got %q", got)
		}
	}
}

func TestWebsocketStore_ConcurrentInsertBroadcastDelete(t *testing.T) {
	// run with -race: inserts, broadcasts and deletes all share one lock
	ws := NewWebsocketStore()
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		server, client := wsPair(t)
		go func() { // drain the client so writes never block
			for {
				if _, _, err := client.ReadMessage(); err != nil {
					return
				}
			}
		}()
		wg.Add(2)
		go func() {
			defer wg.Done()
			ws.InsertConn(server, []byte("state"))
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				ws.WriteToAll([]byte("update"))
			}
		}()
	}
	wg.Wait()
	if n := connCount(&ws); n != 10 {
		t.Errorf("%d conns, want 10", n)
	}
}
