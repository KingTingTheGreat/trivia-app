package server

import (
	"net/http"
	env "trivia-app"
	"trivia-app/middleware"
	"trivia-app/router"
)

func Server() *http.Server {
	router := router.Router()
	middlewareStack := middleware.Stack()

	server := http.Server{
		Addr:    ":" + env.Port(),
		Handler: middlewareStack(router),
	}

	return &server
}
