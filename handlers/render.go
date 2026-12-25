package handlers

import (
	"bytes"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net/http"
	"path"
	"strings"
	"trivia-app/dlog"
	"trivia-app/views"
)

type Play struct {
	Ready       bool
	Score       int
	ButtonColor string
}

// templates are parsed once at startup. the files are embedded, so a parse error is a
// programming error and should stop the server immediately rather than break a request later.
var (
	components = template.Must(template.ParseFS(views.Components, "components/*.html"))
	pages      = parsePages()
)

// parsePages builds one template set per page: layout + that page + every component.
// pages each define "content", so they cannot share a set.
func parsePages() map[string]*template.Template {
	files, err := fs.Glob(views.Pages, "pages/*.html")
	if err != nil {
		panic(err)
	}
	m := make(map[string]*template.Template, len(files))
	for _, f := range files {
		tmpl := template.Must(template.New("layout").Parse(views.Layout))
		tmpl = template.Must(tmpl.ParseFS(views.Pages, f))
		tmpl = template.Must(tmpl.ParseFS(views.Components, "components/*.html"))
		m[path.Base(f)] = tmpl
	}
	return m
}

// RenderTemplate renders a full page. The page is rendered to a buffer first, so a template
// error produces a clean 500 instead of a half-rendered page with a 200.
func RenderTemplate(w http.ResponseWriter, filename string, data any) {
	tmpl, ok := pages[filename]
	if !ok {
		dlog.DLog("unknown page template", filename)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "layout", data); err != nil {
		log.Println("error rendering page", filename, err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(buf.Bytes())
}

// RenderComponent renders a fragment. Output is buffered, so on error nothing is written
// rather than a truncated fragment.
func RenderComponent(w io.Writer, filename string, data any) {
	var buf bytes.Buffer
	if err := components.ExecuteTemplate(&buf, strings.TrimSuffix(filename, ".html"), data); err != nil {
		log.Println("error rendering component", filename, err)
		return
	}
	w.Write(buf.Bytes())
}
