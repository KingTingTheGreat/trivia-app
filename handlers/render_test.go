package handlers_test

import (
	"bytes"
	"errors"
	"html/template"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"trivia-app/handlers"
	"trivia-app/handlers/page_handlers"
	"trivia-app/handlers/ws_handlers"
	"trivia-app/util"
	"trivia-app/views"
)

// sample data for rendering each component, keyed by template name
func componentData() map[string]any {
	rows := []ws_handlers.TableRow{
		{Place: 1, Name: "alice", Data: "30", DataDesc: "Points", Icon: true, Color: "#FFD700"},
		{Place: 4, Name: "dave", Data: "2", DataDesc: "Points"},
	}
	table := ws_handlers.LeaderboardData{
		TableId: "leaderboard", Title: "Leaderboard", Description: "Top players by score",
		EmptyMessage: "Nobody yet", TableData: rows, Endpoint: "/leaderboard-ws",
	}
	return map[string]any{
		"admin-form":             page_handlers.AdminData{PlayerList: []string{"alice", "bob"}},
		"buzz-button":            handlers.Play{Ready: true, Score: 3, ButtonColor: "bg-blue-600"},
		"empty-table-state":      table,
		"error-message":          struct{ Error string }{"something went wrong"},
		"loading-spinner":        nil,
		"page-section":           page_handlers.PageSection{Title: "T", Description: "D", Path: "/p"},
		"player-data":            handlers.Play{Ready: true, Score: 3, ButtonColor: "bg-blue-600"},
		"playerlist-dropdown":    ws_handlers.PlayerListData{PlayerList: []string{"alice", "bob"}},
		"playerlist-dropdown-ws": ws_handlers.PlayerListData{PlayerList: []string{"alice", "bob"}},
		"popup":                  nil,
		"table-body":             table,
		"table-display":          table,
		"trophy-icon":            nil,
	}
}

func componentFiles(t *testing.T) []string {
	t.Helper()
	entries, err := fs.ReadDir(views.Components, "components")
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".html") {
			files = append(files, e.Name())
		}
	}
	if len(files) == 0 {
		t.Fatal("no component templates found")
	}
	return files
}

func parseComponents(t *testing.T) *template.Template {
	t.Helper()
	tmpl, err := template.ParseFS(views.Components, "components/*.html")
	if err != nil {
		t.Fatalf("components do not parse: %v", err)
	}
	return tmpl
}

// ---------------------------------------------------------------- components

// RenderComponent finds a template by its file name without ".html", so every file
// must define a template named after itself.
func TestComponents_EachFileDefinesTemplateNamedAfterItself(t *testing.T) {
	tmpl := parseComponents(t)
	for _, f := range componentFiles(t) {
		name := strings.TrimSuffix(f, ".html")
		if tmpl.Lookup(name) == nil {
			t.Errorf("%s does not define a template called %q", f, name)
		}
	}
}

func TestComponents_SampleDataCoversEveryComponent(t *testing.T) {
	data := componentData()
	for _, f := range componentFiles(t) {
		name := strings.TrimSuffix(f, ".html")
		if _, ok := data[name]; !ok {
			t.Errorf("componentData() has no sample data for new component %q: add it", name)
		}
	}
}

func TestComponents_ExecuteWithoutError(t *testing.T) {
	tmpl := parseComponents(t)
	for name, data := range componentData() {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := tmpl.ExecuteTemplate(&buf, name, data); err != nil {
				t.Fatalf("execute: %v", err)
			}
			if strings.TrimSpace(buf.String()) == "" {
				t.Errorf("rendered nothing")
			}
		})
	}
}

func TestRenderComponent_WritesSameAsDirectExecution(t *testing.T) {
	tmpl := parseComponents(t)
	for name, data := range componentData() {
		t.Run(name, func(t *testing.T) {
			var want, got bytes.Buffer
			if err := tmpl.ExecuteTemplate(&want, name, data); err != nil {
				t.Fatal(err)
			}
			handlers.RenderComponent(&got, name+".html", data)
			if got.String() != want.String() {
				t.Errorf("RenderComponent output differs from direct execution")
			}
		})
	}
}

// strings.TrimRight(name, ".html") trims a character set, so "admin-form.html" used to
// become "admin-for". TrimSuffix keeps names that end in h, t, m or l intact.
func TestRenderComponent_NamesEndingInTrimmedCharacters(t *testing.T) {
	var buf bytes.Buffer
	handlers.RenderComponent(&buf, "admin-form.html", componentData()["admin-form"])
	out := buf.String()
	for _, want := range []string{`id="admin-form"`, "Reset Buzzers", `<option value="alice">`} {
		if !strings.Contains(out, want) {
			t.Errorf("admin-form output missing %q", want)
		}
	}

	// the same applies to every component whose name ends in one of the cutset characters
	for _, f := range componentFiles(t) {
		name := strings.TrimSuffix(f, ".html")
		if strings.ContainsAny(name[len(name)-1:], "html.t") {
			buf.Reset()
			handlers.RenderComponent(&buf, f, componentData()[name])
			if buf.Len() == 0 {
				t.Errorf("component %q renders nothing; is its name being mangled?", name)
			}
		}
	}
}

func TestRenderComponent_MissingTemplateWritesNothing(t *testing.T) {
	for _, name := range []string{"does-not-exist.html", "", ".html", "admin-for.html"} {
		var buf bytes.Buffer
		handlers.RenderComponent(&buf, name, nil)
		if buf.Len() != 0 {
			t.Errorf("%q: wrote %q for a missing template", name, buf.String())
		}
	}
}

func TestRenderComponent_ErrorMessageEscapesHTML(t *testing.T) {
	var buf bytes.Buffer
	handlers.RenderComponent(&buf, "error-message.html", struct{ Error string }{`<script>alert("x")</script>`})
	out := buf.String()
	if strings.Contains(out, "<script>") {
		t.Errorf("error text must be escaped, got %s", out)
	}
	if !strings.Contains(out, "&lt;script&gt;") {
		t.Errorf("expected escaped script tag in %s", out)
	}
}

func TestRenderComponent_PlayerData(t *testing.T) {
	render := func(p handlers.Play) string {
		var buf bytes.Buffer
		handlers.RenderComponent(&buf, "player-data.html", p)
		return buf.String()
	}

	ready := render(handlers.Play{Ready: true, Score: 17, ButtonColor: "bg-rose-600"})
	for _, want := range []string{`id="player-data"`, "Score: 17", "BUZZ IN", "bg-rose-600"} {
		if !strings.Contains(ready, want) {
			t.Errorf("ready button missing %q", want)
		}
	}
	if strings.Contains(ready, "disabled") {
		t.Errorf("a ready button must not be disabled")
	}

	waiting := render(handlers.Play{Ready: false, Score: -2, ButtonColor: "bg-rose-600"})
	for _, want := range []string{"Score: -2", "Wait", "disabled"} {
		if !strings.Contains(waiting, want) {
			t.Errorf("waiting button missing %q", want)
		}
	}
	if strings.Contains(waiting, "BUZZ IN") || strings.Contains(waiting, "bg-rose-600") {
		t.Errorf("a waiting button must be grey and not say BUZZ IN")
	}
}

func TestRenderComponent_TableBody(t *testing.T) {
	data := componentData()["table-body"]
	var buf bytes.Buffer
	handlers.RenderComponent(&buf, "table-body.html", data)
	out := buf.String()
	for _, want := range []string{`id="leaderboard-table"`, `id="leaderboard-body"`, "alice", "dave", "30", "#FFD700"} {
		if !strings.Contains(out, want) {
			t.Errorf("table missing %q", want)
		}
	}

	buf.Reset()
	empty := ws_handlers.LeaderboardData{TableId: "leaderboard", EmptyMessage: "Nobody yet"}
	handlers.RenderComponent(&buf, "table-body.html", empty)
	out = buf.String()
	if strings.Contains(out, `id="leaderboard-body"`) || !strings.Contains(out, "Nobody yet") || !strings.Contains(out, "No players yet") {
		t.Errorf("empty table should show the empty state:\n%s", out)
	}
}

// ---------------------------------------------------------------- pages

type pageCase struct {
	file string
	data any
	want []string
}

func pageCases() []pageCase {
	leaderboard := ws_handlers.LeaderboardData{TableId: "leaderboard", Title: "Leaderboard", Description: "d", Endpoint: "/leaderboard-ws"}
	buzzed := ws_handlers.LeaderboardData{TableId: "buzzed-in", Title: "Buzzed In", Description: "d", Endpoint: "/buzzed-in-ws"}
	return []pageCase{
		{"admin.html", page_handlers.AdminData{Leaderboard: leaderboard, BuzzedIn: buzzed, PlayerList: []string{"alice"}}, []string{"Admin Panel", `<option value="alice">`}},
		{"buzzed-in.html", buzzed, []string{`ws-connect="/buzzed-in-ws"`}},
		{"game.html", page_handlers.GameData{Leaderboard: leaderboard, BuzzedIn: buzzed}, []string{`ws-connect="/leaderboard-ws"`, `ws-connect="/buzzed-in-ws"`}},
		{"home.html", page_handlers.HomeData{Name: "alice"}, []string{"Enter your name:", `value="alice"`}},
		{"join.html", page_handlers.JoinData{URL: "http://127.0.0.1:8080", QRCode: "qr"}, []string{"Scan the QR code", "http://127.0.0.1:8080"}},
		{"leaderboard.html", leaderboard, []string{`ws-connect="/leaderboard-ws"`}},
		{"pages.html", page_handlers.PagesData{Pages: []page_handlers.PageSection{{Title: "Home", Description: "d", Path: "/"}}}, []string{"Pages", "Home"}},
		{"play.html", page_handlers.PlayData{Name: "alice"}, []string{"Hi alice!", `ws-connect="/buzz"`}},
	}
}

func TestPages_SampleDataCoversEveryPage(t *testing.T) {
	entries, err := fs.ReadDir(views.Pages, "pages")
	if err != nil {
		t.Fatal(err)
	}
	covered := map[string]bool{}
	for _, c := range pageCases() {
		covered[c.file] = true
	}
	for _, e := range entries {
		if !covered[e.Name()] {
			t.Errorf("no test data for page %q: add it to pageCases()", e.Name())
		}
	}
}

// executePage runs a page through the layout exactly like handlers.RenderTemplate
// but returns the error that RenderTemplate swallows.
func executePage(file string, data any) (string, error) {
	tmpl := template.Must(template.New("layout").Parse(views.Layout))
	tmpl = template.Must(tmpl.ParseFS(views.Pages, "pages/"+file))
	tmpl = template.Must(tmpl.ParseFS(views.Components, "components/*.html"))
	var buf bytes.Buffer
	err := tmpl.ExecuteTemplate(&buf, "layout", data)
	return buf.String(), err
}

func TestPages_ExecuteWithoutError(t *testing.T) {
	for _, c := range pageCases() {
		t.Run(c.file, func(t *testing.T) {
			out, err := executePage(c.file, c.data)
			if err != nil {
				t.Fatalf("execute: %v", err)
			}
			for _, want := range c.want {
				if !strings.Contains(out, want) {
					t.Errorf("page missing %q", want)
				}
			}
		})
	}
}

func TestRenderTemplate_RendersFullLayout(t *testing.T) {
	for _, c := range pageCases() {
		t.Run(c.file, func(t *testing.T) {
			w := httptest.NewRecorder()
			handlers.RenderTemplate(w, c.file, c.data)
			body := strings.TrimSpace(w.Body.String())

			if !strings.HasPrefix(body, "<!doctype html>") || !strings.HasSuffix(body, "</html>") {
				t.Fatalf("page is not a complete document; tail: %q", body[max(0, len(body)-120):])
			}
			// every page gets the shared scripts and stylesheet from the layout
			for _, want := range []string{"/public/htmx.js", "/public/htmx-ws.js", "/public/play-ws.js", "/public/output.css", "const loading = `"} {
				if !strings.Contains(body, want) {
					t.Errorf("layout missing %q", want)
				}
			}
			for _, want := range c.want {
				if !strings.Contains(body, want) {
					t.Errorf("page missing %q", want)
				}
			}
		})
	}
}

func TestRenderTemplate_EscapesData(t *testing.T) {
	w := httptest.NewRecorder()
	handlers.RenderTemplate(w, "home.html", page_handlers.HomeData{Name: `"><script>x</script>`})
	if strings.Contains(w.Body.String(), "<script>x</script>") {
		t.Errorf("name must be escaped")
	}
}

func TestRenderTemplate_UnknownPageIs500(t *testing.T) {
	w := httptest.NewRecorder()
	handlers.RenderTemplate(w, "nope.html", nil)
	if w.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", w.Code)
	}
}

// a template that fails mid-render must not leak the half-rendered page
func TestRenderTemplate_ExecuteErrorIs500WithNoPartialBody(t *testing.T) {
	w := httptest.NewRecorder()
	// join.html reads .URL and .QRCode; a type with neither fails after the layout head is written
	handlers.RenderTemplate(w, "join.html", struct{ Wrong int }{1})
	if w.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", w.Code)
	}
	if strings.Contains(w.Body.String(), "<!doctype") || strings.Contains(w.Body.String(), "<html") {
		t.Errorf("partial page leaked into the error response: %q", w.Body.String())
	}
}

func TestRenderComponent_ExecuteErrorWritesNothing(t *testing.T) {
	var buf bytes.Buffer
	handlers.RenderComponent(&buf, "table-body.html", struct{ Wrong int }{1})
	if buf.Len() != 0 {
		t.Errorf("wrote %q on error, want nothing", buf.String())
	}
}

func TestRenderTemplate_SetsHTMLContentType(t *testing.T) {
	w := httptest.NewRecorder()
	handlers.RenderTemplate(w, "home.html", page_handlers.HomeData{})
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q", ct)
	}
}

func TestRenderTemplate_ConcurrentUse(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			handlers.RenderTemplate(w, "home.html", page_handlers.HomeData{Name: "x"})
			var b bytes.Buffer
			handlers.RenderComponent(&b, "error-message.html", util.ErrorData{Error: "e"})
		}()
	}
	wg.Wait()
}

// ---------------------------------------------------------------- QR code

func TestQrCode_ReturnsPNG(t *testing.T) {
	t.Setenv("IP", "127.0.0.1")
	oldObj, oldErr := handlers.QrCodeObj, handlers.QrCodeErr
	t.Cleanup(func() { handlers.QrCodeObj, handlers.QrCodeErr = oldObj, oldErr })

	handlers.InitQrCode()
	if handlers.QrCodeErr != nil {
		t.Fatalf("InitQrCode: %v", handlers.QrCodeErr)
	}
	if got, want := handlers.QrCodeObj.Content, "http://127.0.0.1:8080"; got != want {
		t.Errorf("QR content = %q, want %q", got, want)
	}

	w := httptest.NewRecorder()
	handlers.QrCode(w, httptest.NewRequest("GET", "/public/qrcode.png", nil))
	if w.Code != 200 {
		t.Errorf("status = %d", w.Code)
	}
	if !bytes.HasPrefix(w.Body.Bytes(), []byte("\x89PNG\r\n\x1a\n")) {
		n := min(8, w.Body.Len())
		t.Errorf("body is not a PNG, starts with %q", w.Body.Bytes()[:n])
	}
}

func TestInitQrCode_UsesConfiguredIP(t *testing.T) {
	oldObj, oldErr := handlers.QrCodeObj, handlers.QrCodeErr
	t.Cleanup(func() { handlers.QrCodeObj, handlers.QrCodeErr = oldObj, oldErr })

	t.Setenv("IP", "")
	handlers.InitQrCode()
	if handlers.QrCodeObj == nil || handlers.QrCodeObj.Content != "http://localhost:8080" {
		t.Errorf("default QR content should point at localhost, got %+v", handlers.QrCodeObj)
	}

	t.Setenv("IP", "192.168.1.20")
	handlers.InitQrCode()
	if handlers.QrCodeObj.Content != "http://192.168.1.20:8080" {
		t.Errorf("QR content = %q", handlers.QrCodeObj.Content)
	}
}

func TestQrCode_WritesNothingOnError(t *testing.T) {
	oldObj, oldErr := handlers.QrCodeObj, handlers.QrCodeErr
	t.Cleanup(func() { handlers.QrCodeObj, handlers.QrCodeErr = oldObj, oldErr })
	handlers.QrCodeObj, handlers.QrCodeErr = nil, errors.New("boom")

	w := httptest.NewRecorder()
	handlers.QrCode(w, httptest.NewRequest("GET", "/public/qrcode.png", nil))
	if w.Body.Len() != 0 {
		t.Errorf("wrote %d bytes despite QrCodeErr", w.Body.Len())
	}
}
