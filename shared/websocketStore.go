package shared

import (
	"sync"
	"trivia-app/dlog"
	"trivia-app/util"

	"github.com/gorilla/websocket"
)

type websocketStore struct {
	mu            sync.RWMutex
	websocketData map[*websocket.Conn]bool
}

func (ws *websocketStore) InsertConn(conn *websocket.Conn, state []byte) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if err := util.Send(conn, state); err != nil {
		dlog.DLog("error queueing initial state", err)
		conn.Close()
		return
	}
	ws.websocketData[conn] = true
}

func (ws *websocketStore) DeleteConn(conn *websocket.Conn) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	delete(ws.websocketData, conn)
}

func (ws *websocketStore) WriteToAll(data []byte) {
	dlog.DLog("write to all")
	ws.mu.Lock()
	defer ws.mu.Unlock()
	dlog.DLog("got lock", len(ws.websocketData))

	for conn := range ws.websocketData {
		dlog.DLog("writing to conn")
		if err := util.Send(conn, data); err != nil {
			// too far behind. closing makes the conn's read loop exit, which removes it from the store
			dlog.DLog("error queueing for conn", err)
			conn.Close()
		}
	}
}

func (ws *websocketStore) KeepAlive(conn *websocket.Conn) {
	defer func(conn *websocket.Conn) {
		// closing websocket is handled in util.HandleWebSocket
		dlog.DLog("deleting conn from websocket store")
		ws.DeleteConn(conn)
	}(conn)
	util.HandleWebSocket(conn)
}

func NewWebsocketStore() websocketStore {
	return websocketStore{
		mu:            sync.RWMutex{},
		websocketData: make(map[*websocket.Conn]bool),
	}
}
