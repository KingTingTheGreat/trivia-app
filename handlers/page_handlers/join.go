package page_handlers

import (
	"net/http"
	env "trivia-app"
	"trivia-app/handlers"
)

type JoinData struct {
	URL    string
	QRCode string
}

func Join(w http.ResponseWriter, r *http.Request) {
	// QrCodeObj is nil if the code could not be generated; still show the join url
	url := env.GetIP()
	var qrCodeStr string
	if handlers.QrCodeErr == nil && handlers.QrCodeObj != nil {
		url = handlers.QrCodeObj.Content
		qrCodeStr = handlers.QrCodeObj.ToString(false)
	}

	handlers.RenderTemplate(w, "join.html", JoinData{URL: url, QRCode: qrCodeStr})
}
