package page_handlers

import (
	"fmt"
	"log"
	"net/http"
	"trivia-app/handlers"
	"trivia-app/shared"
	"trivia-app/util"
)

type PlayData struct {
	Name string
}

func Play(w http.ResponseWriter, r *http.Request) {
	log.Println("play handler")
	name := r.PathValue("name")

	ctx := r.Context()
	player, ok := ctx.Value("player").(*shared.Player)
	if ok && player.Name != name {
		log.Println("redirecting to exact name", player.Name)
		util.Redirect(w, r, fmt.Sprintf("/play/%s", player.Name))
		return
	} else if !ok || player.CleanName != util.CleanName(name) {
		log.Println("player does not exist")
		util.Redirect(w, r, "/")
		return
	}

	log.Println("name", name)
	handlers.RenderTemplate(w, "play.html", PlayData{Name: name})
}
