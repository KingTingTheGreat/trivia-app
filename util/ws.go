package util

import (
	"encoding/json"
	"errors"
	"sync"
	"time"
	"trivia-app/dlog"

	"github.com/gorilla/websocket"
)

const (
	// the server pings every PING_EVERY; browsers answer with a pong automatically.
	// the connection is dropped if no pong (or other frame) arrives within PONG_WAIT.
	PING_EVERY = 15 * time.Second
	PONG_WAIT  = 30 * time.Second
	// time allowed to write a ping frame
	PING_WRITE_WAIT = 5 * time.Second
	// time allowed to write a message. a client that can't take a message in this
	// long is treated as dead, so one stalled connection can't block everyone else.
	WRITE_WAIT = 5 * time.Second
)

// WriteText sends a text message with a write deadline.
// like any gorilla write, it must not be called concurrently on the same conn.
func WriteText(conn *websocket.Conn, data []byte) error {
	conn.SetWriteDeadline(time.Now().Add(WRITE_WAIT))
	return conn.WriteMessage(websocket.TextMessage, data)
}

// OUTBOX_SIZE is how many messages may be queued for one connection. A client that falls
// this far behind is dropped.
const OUTBOX_SIZE = 32

var (
	errOutboxFull   = errors.New("websocket outbox full")
	errOutboxClosed = errors.New("websocket outbox closed")
)

type outbox struct {
	queue chan []byte
	done  chan struct{}
	once  sync.Once
}

func (ob *outbox) stop() { ob.once.Do(func() { close(ob.done) }) }

// outboxes holds one writer per connection that Send has been used on.
var outboxes sync.Map // *websocket.Conn -> *outbox

// Send queues data to be written to conn and returns immediately. Each connection has its own
// writer goroutine, so a client that is slow or stalled only delays itself: callers (the player
// store goroutine, broadcasts holding a lock) never wait on a network write. Messages to one conn
// are delivered in the order Send was called.
//
// It returns an error if the conn's queue is full or the conn was released; the caller should
// then drop the client. A failed network write closes the conn from the writer goroutine.
//
// All data messages to a conn must go through Send; never mix it with WriteText on the same
// conn. Call ReleaseConn when the conn is finished with so the writer goroutine exits.
func Send(conn *websocket.Conn, data []byte) error {
	var ob *outbox
	if v, ok := outboxes.Load(conn); ok {
		ob = v.(*outbox)
	} else {
		fresh := &outbox{queue: make(chan []byte, OUTBOX_SIZE), done: make(chan struct{})}
		if v, loaded := outboxes.LoadOrStore(conn, fresh); loaded {
			ob = v.(*outbox)
		} else {
			ob = fresh
			go ob.run(conn)
		}
	}

	select {
	case <-ob.done:
		return errOutboxClosed
	default:
	}
	select {
	case ob.queue <- data:
		return nil
	default:
		return errOutboxFull
	}
}

func (ob *outbox) run(conn *websocket.Conn) {
	// the entry is only removed once this goroutine is finished writing, so a later Send can
	// never start a second writer while this one is still mid-write on the same conn
	defer outboxes.CompareAndDelete(conn, ob)
	for {
		select {
		case <-ob.done:
			return
		default:
		}
		select {
		case data := <-ob.queue:
			if err := WriteText(conn, data); err != nil {
				// closing makes the conn's read loop exit, which cleans up after it
				dlog.DLog("error writing to websocket", err)
				conn.Close()
				ob.stop()
				return
			}
		case <-ob.done:
			return
		}
	}
}

// ReleaseConn stops conn's writer goroutine, discarding anything still queued; Send on the conn
// fails afterwards. Safe to call more than once, and on conns Send was never used on.
func ReleaseConn(conn *websocket.Conn) {
	if v, ok := outboxes.Load(conn); ok {
		v.(*outbox).stop()
	}
}

// CloseWS sends a close frame with the given code and reason, then closes conn.
// safe to call concurrently with other writes and from any goroutine.
func CloseWS(conn *websocket.Conn, code int, reason string) {
	ReleaseConn(conn)
	conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
	conn.Close()
}

// Coalesce waits for wait, then discards everything queued on ch, so a burst of
// signals results in a single update.
func Coalesce(ch <-chan bool, wait time.Duration) {
	time.Sleep(wait)
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

type WSMsg struct {
	Name    string `json:"name"`
	Headers struct {
		Url string `json:"HX-Current-URL"`
	} `json:"HEADERS"`
}

// StartHeartbeat pings conn periodically and extends the read deadline whenever
// a pong arrives. It requires a goroutine to be reading from conn, because
// gorilla only processes control frames inside ReadMessage. Call the returned
// function to stop the heartbeat goroutine; it does not close conn.
func StartHeartbeat(conn *websocket.Conn) (stop func()) {
	return startHeartbeat(conn, PING_EVERY, PONG_WAIT)
}

// startHeartbeat is StartHeartbeat with configurable timings, so tests don't have to wait 15s.
func startHeartbeat(conn *websocket.Conn, pingEvery, pongWait time.Duration) (stop func()) {
	conn.SetReadDeadline(time.Now().Add(pongWait))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(pongWait))
	})

	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(pingEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				// WriteControl is safe to call concurrently with other writes
				err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(PING_WRITE_WAIT))
				if err != nil {
					dlog.DLog("error pinging websocket", err)
					return
				}
			case <-done:
				return
			}
		}
	}()

	return func() { close(done) }
}

// HandleWebSocket keeps a receive-only websocket alive until it errors or times out,
// then closes it.
func HandleWebSocket(conn *websocket.Conn) {
	stop := StartHeartbeat(conn)
	defer func() {
		stop()
		ReleaseConn(conn)
		dlog.DLog("closing websocket connection")
		if err := conn.Close(); err != nil {
			dlog.DLog("error closing websocket")
		}
	}()

	for {
		// incoming messages are ignored; reading is needed to process pongs and detect closes
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
	}
}

// ParseWSMsg decodes a message sent by htmx's ws extension.
func ParseWSMsg(p []byte) (WSMsg, error) {
	var body WSMsg
	err := json.Unmarshal(p, &body)
	return body, err
}
