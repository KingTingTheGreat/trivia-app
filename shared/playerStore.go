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
	CleanName   string
	Name        string
	Score       int
	ButtonReady bool
	ButtonColor string
	LastUpdate  time.Time
	BuzzedIn    time.Time
	Websocket   *websocket.Conn
	WsClose     chan bool
}

type UpdatePlayer struct {
	ScoreDiff   *int
	ButtonReady *bool
	LastUpdate  *time.Time
}

type playerStore struct {
	mu          sync.RWMutex
	playerData  map[string]Player
	playerNames map[string]string

	actionChan chan any
}

// input types for actionChan
type NameToToken struct {
	name string
	c    chan<- string
}
type BuzzIn struct {
	token string
	name  string
	c     chan<- error
}
type CreateOne struct {
	name string
	c    chan<- string
	e    chan<- error
}
type ReadOne struct {
	token string
	c     chan<- Player
}
type ReadAll struct {
	c chan<- []Player
}
type UpdateOne struct {
	token   string
	updates UpdatePlayer
	e       chan<- error
}
type UpdateWS struct {
	token  string
	ws     *websocket.Conn
	setNil bool
	e      chan<- error
}
type DeleteOne struct {
	token string
	e     chan<- error
}
type UpdatePlayerScreen struct {
	token string
}
type ResetBuzzers struct{}
type ResetGame struct{}

func (ps *playerStore) Start() {
	for {
		rawInput := <-ps.actionChan
		switch input := rawInput.(type) {
		case NameToToken:
			token := ps.playerNames[util.CleanName(input.name)]
			input.c <- token

		case BuzzIn:
			player, ok := ps.playerData[input.token]
			if !ok || player.Name != input.name {
				input.c <- errors.New("invalid token or name")
			} else if !player.BuzzedIn.IsZero() {
				dlog.DLog("already buzzed in")
				input.c <- nil
			} else {
				player.BuzzedIn = time.Now()
				player.ButtonReady = false
				ps.playerData[input.token] = player

				input.c <- nil
			}

		case CreateOne:
			name := util.CleanName(input.name)
			if input.name == "" {
				input.e <- errors.New("no player name provided")
			} else if util.HasInvalidChar(name) {
				input.e <- errors.New("name can only contain characters a-Z, 0-9, -, and _")
			} else if ps.playerNames[name] != "" {
				input.e <- errors.New("a player with this name already exists")
			} else {
				token := uuid.New().String()
				for {
					if _, taken := ps.playerData[token]; !taken {
						break
					}
					token = uuid.New().String()
				}

				player := Player{
					CleanName:   name,
					Name:        input.name,
					Score:       0,
					ButtonReady: true,
					ButtonColor: util.RandomTwColor(),
					LastUpdate:  time.Now(),
					BuzzedIn:    time.Time{},
					Websocket:   nil,
					WsClose:     make(chan bool, 1),
				}

				ps.playerData[token] = player
				ps.playerNames[name] = token

				dlog.DLog("Number of players:", len(ps.playerData))
				input.c <- token
			}

		case ReadOne:
			fmt.Println("getting data for player", input.token)
			p := ps.playerData[input.token]
			input.c <- p

		case ReadAll:
			var allPlayers []Player
			for _, player := range ps.playerData {
				allPlayers = append(allPlayers, player)
			}
			input.c <- allPlayers

		case UpdateOne:
			var player Player
			var ok bool
			// check this player exists
			if player, ok = ps.playerData[input.token]; !ok {
				dlog.DLog("player not found")
				input.e <- errors.New("player not found")
				continue
			}

			// update the player attributes
			if input.updates.ScoreDiff != nil {
				player.Score += *input.updates.ScoreDiff
			}
			if input.updates.ButtonReady != nil {
				player.ButtonReady = *input.updates.ButtonReady
			}
			if input.updates.LastUpdate != nil {
				player.LastUpdate = *input.updates.LastUpdate
			}

			player.LastUpdate = time.Now()
			ps.playerData[input.token] = player

			input.e <- nil

		case UpdateWS:
			var player Player
			var ok bool
			// check this player exists
			if player, ok = ps.playerData[input.token]; !ok {
				dlog.DLog("player not found")
				input.e <- errors.New("player not found")
				continue
			}

			if player.Websocket == input.ws && input.setNil {
				player.Websocket = nil
				ps.playerData[input.token] = player
			} else if player.Websocket != input.ws && !input.setNil {
				dlog.DLog("updating player with new websocket", player.Name)
				if player.Websocket != nil {
					// TODO close websocket here instead of goroutine. goroutine will not work
					player.Websocket.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(4000, "replaced"), time.Now().Add(time.Second))
					player.Websocket.Close()
				}

				player.Websocket = input.ws
				ps.playerData[input.token] = player
			}

			input.e <- nil

		case DeleteOne:
			var player Player
			var ok bool
			if player, ok = ps.playerData[input.token]; !ok {
				input.e <- errors.New("player not found")
				continue
			}

			if player.Websocket != nil {
				go func() { player.WsClose <- true }()
			}

			dlog.DLog("deleting player from store", player.Name)
			delete(ps.playerData, input.token)
			delete(ps.playerNames, player.CleanName)
			input.e <- nil

		case UpdatePlayerScreen:
			p, ok := ps.playerData[input.token]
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

		case ResetBuzzers:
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
						go func() { player.WsClose <- true }()
					}
				} else {
					dlog.DLog("websocket is nil")
				}

				ps.playerData[token] = player
			}

		case ResetGame:
			// close websocket connections
			for _, player := range ps.playerData {
				go func() { player.WsClose <- true }()
			}

			// reset player data and names/tokens
			ps.playerData = make(map[string]Player)
			ps.playerNames = make(map[string]string)
		}
	}
}

func (ps *playerStore) UpdatePlayerScreen(token string) {
	ps.actionChan <- UpdatePlayerScreen{token}
}

// returns existing player data
func (ps *playerStore) GetPlayer(token string) (Player, bool) {
	dlog.DLog("GetPlayer()")

	c := make(chan Player)
	ps.actionChan <- ReadOne{token, c}

	player := <-c
	ok := !reflect.ValueOf(player).IsZero()
	dlog.DLog("got player", player, ok)
	return player, ok
}

// creates a new player and returns the token
func (ps *playerStore) InsertPlayer(name string) (string, error) {
	dlog.DLog("InsertPlayer()")

	c := make(chan string)
	e := make(chan error)
	ps.actionChan <- CreateOne{name, c, e}

	select {
	case token := <-c:
		return token, nil
	case err := <-e:
		return "", err
	}
}

// updates an existing player
func (ps *playerStore) PutPlayer(token string, updates UpdatePlayer) error {
	dlog.DLog("PutPlayer()")

	e := make(chan error)
	ps.actionChan <- UpdateOne{token, updates, e}

	err := <-e
	return err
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

// only nils if ws is the current websocket connection and setNil is true
func (ps *playerStore) SetPlayerWS(token string, ws *websocket.Conn, setNil bool) error {
	dlog.DLog("SetPlayerWS()")

	e := make(chan error)
	ps.actionChan <- UpdateWS{token, ws, setNil, e}

	err := <-e
	return err
}

// deletes the player
func (ps *playerStore) DeletePlayer(token string) error {
	dlog.DLog("DeletePlayer()")
	e := make(chan error)
	ps.actionChan <- DeleteOne{token, e}

	err := <-e
	return err
}

// returns a list of all players
func (ps *playerStore) AllPlayers() []Player {
	dlog.DLog("AllPlayers()")

	c := make(chan []Player)
	ps.actionChan <- ReadAll{c}

	allPlayers := <-c
	return allPlayers
}

// returns the token for a given player name
func (ps *playerStore) NameToToken(name string) (string, bool) {
	dlog.DLog("NameToToken()")

	c := make(chan string)
	ps.actionChan <- NameToToken{name, c}

	token := <-c
	ok := len(token) > 0 // will be empty string if not found
	return token, ok
}

func (ps *playerStore) BuzzIn(token, name string) error {
	dlog.DLog("BuzzIn()")

	c := make(chan error)
	ps.actionChan <- BuzzIn{token, name, c}

	err := <-c
	return err
}

func (ps *playerStore) ResetBuzzers() {
	dlog.DLog("ResetBuzzers()")
	ps.actionChan <- ResetBuzzers{}
}

func (ps *playerStore) ResetGame() {
	dlog.DLog("ResetGame()")
	ps.actionChan <- ResetGame{}
}

var PlayerStore playerStore = playerStore{
	mu:          sync.RWMutex{},
	playerData:  make(map[string]Player),
	playerNames: make(map[string]string),

	actionChan: make(chan any, 50),
}
