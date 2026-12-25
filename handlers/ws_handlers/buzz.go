package ws_handlers

import (
	"net/http"
	"net/url"
	"strings"
	"time"
	"trivia-app/dlog"
	"trivia-app/shared"
	"trivia-app/util"

	"github.com/gorilla/websocket"
)

func parseName(urlString string) string {
	urlSplit := strings.Split(urlString, "/")
	name, err := url.PathUnescape(urlSplit[len(urlSplit)-1])
	if err != nil {
		return ""
	}
	return name
}

// rejectWS tells the client its verification failed with a policy-violation close code, which
// the page treats as final instead of retrying like it does for a dropped connection (1006).
func rejectWS(conn *websocket.Conn, reason string) {
	util.CloseWS(conn, websocket.ClosePolicyViolation, reason)
}

func BuzzWS(w http.ResponseWriter, r *http.Request) {
	dlog.DLog("web socket")

	ctx := r.Context()
	token, ok := ctx.Value("token").(string)
	if !ok {
		dlog.DLog("no token")
		util.Redirect(w, r, "/")
		return
	}

	player, ok := ctx.Value("player").(*shared.Player)
	if !ok {
		dlog.DLog("player does not exist")
		util.Redirect(w, r, "/")
		return
	}
	dlog.DLog("player exists")

	dlog.DLog("upgrading to websocket")
	// upgrade to websocket
	conn, err := shared.Upgrader.Upgrade(w, r, nil)
	if err != nil {
		dlog.DLog("error upgrading connection to websocket")
		util.Redirect(w, r, "/")
		return
	}

	dlog.DLog("handling created websocket")
	websocketHandler(conn, token, player)
}

func websocketHandler(conn *websocket.Conn, token string, playerRef *shared.Player) {
	player := *playerRef
	dlog.DLog("websocketHandler()")
	defer func(conn *websocket.Conn) {
		dlog.DLog("closing websocket", player.Name)
		shared.PlayerStore.SetPlayerWS(token, conn, true)
		util.ReleaseConn(conn)
		err := conn.Close()
		if err != nil {
			dlog.DLog("error closing websocket connection")
		}
	}(conn)

	dlog.DLog("reading message")
	// first message is used to verify player, not buzz in.
	// deadline so a client that never sends it can't hold the connection open
	conn.SetReadDeadline(time.Now().Add(util.PONG_WAIT))
	_, p, err := conn.ReadMessage()
	if err != nil {
		dlog.DLog("could not read from websocket")
		return
	}

	body, err := util.ParseWSMsg(p)
	if err != nil {
		dlog.DLog("error decoding message from websocket", string(p))
		rejectWS(conn, "bad verification message")
		return
	}

	name := parseName(body.Headers.Url)
	if player.Name != name {
		dlog.DLog("name and token do not match", name, token)
		rejectWS(conn, "name does not match player")
		return
	}

	// update player store entry with websocket
	err = shared.PlayerStore.SetPlayerWS(token, conn, false)
	if err != nil {
		dlog.DLog("race condition!!!")
		rejectWS(conn, "player no longer exists")
		return
	}

	shared.PlayerStore.UpdatePlayerScreen(token)

	go func() { shared.LeaderboardChan <- true }()

	// server pings; browser pongs extend the read deadline
	stopHeartbeat := util.StartHeartbeat(conn)
	defer stopHeartbeat()

	killChan := make(chan bool, 1)
	readFunc := func() {
		defer func() { dlog.DLog("ending readFunc", player.Name); killChan <- true }()
		for {
			dlog.DLog("buzz ws loop")

			// await message from client
			_, p, err := conn.ReadMessage()
			if err != nil {
				dlog.DLog("websocket reading error: ", player.Name, err.Error())
				return
			}
			body, err := util.ParseWSMsg(p)
			if err != nil {
				dlog.DLog("error unmarshaling from ws", player.Name, err.Error())
				continue
			}
			msg := body.Name
			dlog.DLog("websocket message:", name, msg)

			err = shared.PlayerStore.BuzzIn(token, msg)
			if msg == name && err == nil {
				// buzz in
				dlog.DLog(name, "buzzed in")
				shared.PlayerStore.UpdatePlayerScreen(token)

				go func() { shared.BuzzedInChan <- true }()
				continue
			}
			dlog.DLog(name, "failed to buzz", err)
		}
	}

	go readFunc()

	// the player store closes conn to kick the player (removed, replaced, failed write),
	// which makes readFunc fail and signal killChan
	<-killChan
	dlog.DLog("kill chan")
}
