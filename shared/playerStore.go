package shared

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"
	"trivia-app/dlog"
	"trivia-app/handlers"
	"trivia-app/util"
	"uuid"

	"github.com/gorilla/websocket"
)

type Player struct {
	CleanName        string
	Name             string
	Score            int
	ButtonReady      bool
	ButtonColor      string
	CorrectQuestions []string
	LastUpdate       time.Time
	BuzzedIn         time.Time
	Websocket        *websocket.Conn
	WsClose          chan bool
}

type UpdatePlayer struct {
	ScoreDiff   *int
	ButtonReady *bool
	LastUpdate  *time.Time
	BuzzedIn    *time.Time
	Websocket   *websocket.Conn
}

type playerStore struct {
	mu          sync.RWMutex
	playerData  map[string]Player
	playerNames map[string]string

	write chan any

	nameToToken chan NameToToken

	readOne chan ReadOne
	readAll chan ReadAll

	updatePlayerScreen chan string
	resetBuzzers       chan bool
	resetGame          chan bool
}

type NameToToken struct {
	name string
	c    chan<- string
}
type ReadOne struct {
	token string
	c     chan<- Player
}
type ReadAll struct {
	c chan<- []Player
}

func (ps *playerStore) Start() {
	for {
		select {
		case data := <-ps.write:
			fmt.Println("writing data", data)

		case input := <-ps.nameToToken:
			token := ps.playerNames[util.CleanName(input.name)]
			input.c <- token // will be empty string if not found

		case input := <-ps.readOne:
			fmt.Println("getting data for player", input.token)
			p := ps.playerData[input.token]
			input.c <- p

		case input := <-ps.readAll:
			var allPlayers []Player
			for _, player := range ps.playerData {
				allPlayers = append(allPlayers, player)
			}
			input.c <- allPlayers

		case token := <-ps.updatePlayerScreen:
			p, ok := ps.playerData[token]
			if !ok {
				continue
			}

			var buf bytes.Buffer
			handlers.RenderComponent(&buf, "player-data.html", handlers.Play{Ready: p.ButtonReady, Score: p.Score, ButtonColor: p.ButtonColor})

			if p.Websocket != nil {
				err := p.Websocket.WriteMessage(websocket.TextMessage, buf.Bytes())
				if err != nil {
					dlog.DLog("error updating player websocket", p.Name, err)
				}

			} else {
				dlog.DLog("websocket is nil")
			}

		case <-ps.resetBuzzers:
			for token, player := range ps.playerData {
				// update vars
				player.ButtonReady = true
				player.BuzzedIn = time.Time{}
				dlog.DLog("reseting buzzer for", player.Name)

				// buffer containing ready buzzer
				var buf bytes.Buffer
				handlers.RenderComponent(&buf, "player-data.html", handlers.Play{Ready: player.ButtonReady, Score: player.Score, ButtonColor: player.ButtonColor})

				// send message to websocket/client
				if player.Websocket != nil {
					err := player.Websocket.WriteMessage(websocket.TextMessage, buf.Bytes())
					// TODO: FIX THIS ERROR HANDLING. probably causes error with wshandler if ws already closed
					if err != nil {
						dlog.DLog("error reseting buzzer")
						player.WsClose <- true
					}
				} else {
					dlog.DLog("websocket is nil")
				}

				ps.playerData[token] = player
			}

		case <-ps.resetGame:
			// close websocket connections
			for _, player := range ps.playerData {
				player.WsClose <- true
			}

			// reset player data and names/tokens
			ps.playerData = make(map[string]Player)
			ps.playerNames = make(map[string]string)
		}
	}
}

func (ps *playerStore) UpdatePlayerScreen(token string) {
	ps.updatePlayerScreen <- token
}

// returns existing player data
func (ps *playerStore) GetPlayer(token string) (Player, bool) {
	dlog.DLog("GetPlayer()")

	c := make(chan Player)
	ps.readOne <- ReadOne{token, c}

	player := <-c
	ok := reflect.ValueOf(player).IsZero()
	return player, ok
}

// creates a new player and returns the token
func (ps *playerStore) InsertPlayer(playerName string) (string, error) {
	cleanName := util.CleanName(playerName)
	if playerName == "" || cleanName == "" {
		return "", errors.New("no player name provided")
	}

	dlog.DLog("InsertPlayer()")
	defer dlog.DLog("leaving InsertPlayer()")
	ps.mu.Lock()
	defer ps.mu.Unlock()

	if ps.playerNames[cleanName] != "" {
		dlog.DLog(ps.playerData[ps.playerNames[cleanName]])
		return "", errors.New("a player with this name already exists")
	}

	token := uuid.New().String()
	for _, ok := ps.playerData[token]; ok; {
		token = uuid.New().String()
	}

	player := Player{
		CleanName:        cleanName,
		Name:             playerName,
		Score:            0,
		ButtonReady:      true,
		ButtonColor:      util.RandomTwColor(),
		CorrectQuestions: make([]string, 0),
		LastUpdate:       time.Now(),
		BuzzedIn:         time.Time{},
		Websocket:        nil,
		WsClose:          make(chan bool, 1),
	}

	ps.playerData[token] = player
	ps.playerNames[cleanName] = token

	dlog.DLog("Number of players:", len(ps.playerData))
	return token, nil
}

// updates an existing player
func (ps *playerStore) PutPlayer(token string, playerUpdates UpdatePlayer) (Player, error) {
	dlog.DLog("PutPlayer()")
	defer dlog.DLog("leaving PutPlayer()")
	ps.mu.Lock()
	defer ps.mu.Unlock()

	var player Player
	var ok bool
	// check this player exists
	if player, ok = ps.playerData[token]; !ok {
		dlog.DLog("player not found")
		return Player{}, errors.New("player not found")
	}

	// update the player attributes
	if playerUpdates.ScoreDiff != nil {
		player.Score += *playerUpdates.ScoreDiff
	}
	if playerUpdates.ButtonReady != nil {
		player.ButtonReady = *playerUpdates.ButtonReady
	}
	if playerUpdates.LastUpdate != nil {
		player.LastUpdate = *playerUpdates.LastUpdate
	}
	if playerUpdates.BuzzedIn != nil {
		player.BuzzedIn = *playerUpdates.BuzzedIn
	}
	if playerUpdates.Websocket != nil {
		dlog.DLog("updating player with websocket")
		if player.Websocket != nil {
			ps.mu.Unlock()
			// dlog.DLog("CLOSING EXISTING WEBSOCKET")
			player.WsClose <- true
			ps.mu.Lock()
			// } else {
			// dlog.DLog("NO EXISTING WEBSOCKET :)")
		}
		player.Websocket = playerUpdates.Websocket
	}

	player.LastUpdate = time.Now()
	ps.playerData[token] = player

	return player, nil
}

// updates an existing player's score to 0
func (ps *playerStore) ZeroPlayer(token string) error {
	dlog.DLog("ZeroPlayer()")
	defer dlog.DLog("leaving ZeroPlayer()")
	ps.mu.Lock()
	defer ps.mu.Unlock()

	var player Player
	var ok bool
	// check this player exists
	if player, ok = ps.playerData[token]; !ok {
		dlog.DLog("player not found")
		return errors.New("player not found")
	}

	player.Score = 0
	player.LastUpdate = time.Now()
	ps.playerData[token] = player

	return nil
}

func (ps *playerStore) NilPlayerWS(token string, ws *websocket.Conn) error {
	dlog.DLog("NilPlayerWS()")
	defer dlog.DLog("leaving NilPlayerWS()")
	ps.mu.Lock()
	defer ps.mu.Unlock()

	var player Player
	var ok bool
	// check this player exists
	if player, ok = ps.playerData[token]; !ok {
		dlog.DLog("player not found")
		return errors.New("player not found")
	}

	if player.Websocket == ws {
		player.Websocket = nil
		ps.playerData[token] = player
	}

	return nil
}

// deletes the player
func (ps *playerStore) DeletePlayer(token string) error {
	dlog.DLog("DeletePlayer()")
	defer dlog.DLog("leaving DeletePlayer()")
	ps.mu.Lock()
	defer ps.mu.Unlock()
	var player Player
	var ok bool
	if player, ok = ps.playerData[token]; !ok {
		return errors.New("player not found")
	}

	if player.Websocket != nil {
		player.WsClose <- true
	}

	dlog.DLog("deleting player from store")
	delete(ps.playerData, token)
	delete(ps.playerNames, player.CleanName)
	return nil
}

// returns a list of all players
func (ps *playerStore) AllPlayers() []Player {
	dlog.DLog("AllPlayers()")

	c := make(chan []Player)
	ps.readAll <- ReadAll{c}

	allPlayers := <-c
	return allPlayers
}

// returns the token for a given player name
func (ps *playerStore) NameToToken(name string) (string, bool) {
	dlog.DLog("NameToToken()")

	c := make(chan string)
	ps.nameToToken <- NameToToken{name, c}

	token := <-c
	ok := len(token) > 0
	return token, ok
}

func (ps *playerStore) BuzzIn(token, name string) (bool, error) {
	dlog.DLog("BuzzIn()")
	defer dlog.DLog("leaving BuzzIn()")
	ps.mu.Lock()
	player, ok := ps.playerData[token]
	if !ok {
		ps.mu.Unlock()
		return false, fmt.Errorf("invalid token")
	}
	if player.Name != name {
		dlog.DLog("incorrect name", player.Name == name, "pName", player.Name, "name", name)
		ps.mu.Unlock()
		return false, fmt.Errorf("incorrect name")
	}
	if !player.BuzzedIn.IsZero() {
		dlog.DLog("already buzzed in")
		ps.mu.Unlock()
		return false, nil
	}
	ps.mu.Unlock()

	now := time.Now()
	f := false
	_, err := ps.PutPlayer(token, UpdatePlayer{BuzzedIn: &now, ButtonReady: &f})
	if err != nil {
		dlog.DLog("failed to buzz into player store")
		return false, nil
	}

	return true, nil
}

func (ps *playerStore) ResetBuzzers() {
	dlog.DLog("ResetBuzzers()")
	ps.resetBuzzers <- true
}

func (ps *playerStore) ResetGame() {
	dlog.DLog("ResetGame()")
	ps.resetGame <- true
}

var PlayerStore playerStore = playerStore{
	mu:          sync.RWMutex{},
	playerData:  make(map[string]Player),
	playerNames: make(map[string]string),

	write:        make(chan any),
	nameToToken:  make(chan NameToToken),
	readOne:      make(chan ReadOne),
	readAll:      make(chan ReadAll),
	resetBuzzers: make(chan bool),
	resetGame:    make(chan bool),
}
