package util

import (
	"encoding/json"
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

// CloseWS sends a close frame with the given code and reason, then closes conn.
// safe to call concurrently with other writes and from any goroutine.
func CloseWS(conn *websocket.Conn, code int, reason string) {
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
