package ws_handlers

import (
	"bytes"
	"log"
	"net/http"
	"time"
	"trivia-app/dlog"
	"trivia-app/handlers"
	"trivia-app/shared"
	"trivia-app/util"
)

var playerListWS = shared.NewWebsocketStore()

type PlayerListData struct {
	PlayerList []string
}

func PlayerListWS(w http.ResponseWriter, r *http.Request) {
	log.Println("playerlistws()")
	conn, err := shared.Upgrader.Upgrade(w, r, nil)
	if err != nil {
		dlog.DLog("error upgrading player list connection")
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	// send current state (this is for reconnections), then register for broadcasts
	var buf bytes.Buffer
	handlers.RenderComponent(&buf, "playerlist-dropdown.html", PlayerListData{
		PlayerList: AllPlayerNames(),
	})
	playerListWS.InsertConn(conn, buf.Bytes())

	go playerListWS.KeepAlive(conn)
}

func AllPlayerNames() []string {
	allPlayers := shared.PlayerStore.AllPlayers()

	allPlayerNames := make([]string, len(allPlayers))
	for i, player := range allPlayers {
		allPlayerNames[i] = player.Name
	}

	return allPlayerNames
}

func BroadcastPlayerList() {
	for range shared.PlayerListChan {
		var buf bytes.Buffer
		util.Coalesce(shared.PlayerListChan, 50*time.Millisecond)
		dlog.DLog("player list chan", AllPlayerNames())
		handlers.RenderComponent(&buf, "playerlist-dropdown.html", PlayerListData{
			PlayerList: AllPlayerNames(),
		})
		playerListWS.WriteToAll(buf.Bytes())
	}
}
