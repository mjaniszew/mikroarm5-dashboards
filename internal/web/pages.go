package web

import (
	"embed"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

//go:embed templates/*.html
var tplFS embed.FS

//go:embed static
var staticFS embed.FS

type pages struct {
	byName map[string]*template.Template
	login  *template.Template
}

func loadPages() *pages {
	p := &pages{byName: map[string]*template.Template{}}
	for _, n := range []string{"home", "network", "clients", "client_stats", "system", "logs", "settings"} {
		p.byName[n] = template.Must(template.ParseFS(tplFS, "templates/layout.html", "templates/"+n+".html"))
	}
	p.login = template.Must(template.ParseFS(tplFS, "templates/login.html"))
	return p
}

type pageData struct {
	Title    string
	Active   string // highlighted menu item
	Page     string // data-page for app.js; Active when empty
	ClientID string // client_stats: the client's URL id; "" when not found
	Identity string
	HasWAN   bool
	WAN      string
	Wireless string
	Error    string
	PollMs   int64 // refresh interval for app.js, equal to POLL_INTERVAL
}

func (s *server) render(w http.ResponseWriter, status int, t *template.Template, name string, d any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := t.ExecuteTemplate(w, name, d); err != nil {
		s.log.Error("render failed", "template", name, "err", err)
	}
}

func (s *server) newPageData(active, title string) *pageData {
	sn := s.st.Snapshot()
	return &pageData{Title: title, Active: active, Identity: sn.Identity, HasWAN: sn.WAN != nil, PollMs: s.poll.Milliseconds()}
}

func (s *server) page(name, title string, fill func(*pageData)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d := s.newPageData(name, title)
		if fill != nil {
			fill(d)
		}
		s.render(w, 200, s.pages.byName[name], "layout", d)
	})
}

// clientStats serves /client_stats/{id}: one client's tile and traffic
// graph, under the Clients menu item. An invalid or unknown id gives 404.
func (s *server) clientStats(w http.ResponseWriter, r *http.Request) {
	d := s.newPageData("clients", "Client details")
	d.Page = "client_stats"
	status := 200
	if mac, ok := parseClientID(r.PathValue("id")); !ok {
		status = http.StatusNotFound
	} else if _, found := s.st.Client(mac); !found {
		status = http.StatusNotFound
	} else {
		d.ClientID = clientID(mac)
	}
	if status != 200 {
		d.Error = "Client not found"
	}
	s.render(w, status, s.pages.byName["client_stats"], "layout", d)
}

func (s *server) routePublic(mux *http.ServeMux) {
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		if s.auth.Valid(r) {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		s.render(w, 200, s.pages.login, "login", &pageData{})
	})
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		ip := clientIP(r)
		if s.lim.blocked(ip) {
			w.Header().Set("Retry-After", strconv.Itoa(int(loginWindow/time.Second)))
			s.render(w, http.StatusTooManyRequests, s.pages.login, "login", &pageData{Error: "Too many failed attempts. Try again later."})
			return
		}
		if !s.auth.Check(r.FormValue("username"), r.FormValue("password")) {
			s.lim.fail(ip)
			s.render(w, http.StatusUnauthorized, s.pages.login, "login", &pageData{Error: "Invalid username or password."})
			return
		}
		s.lim.reset(ip)
		s.auth.Create(w)
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	mux.HandleFunc("POST /logout", func(w http.ResponseWriter, r *http.Request) {
		s.auth.Destroy(w, r)
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err)
	}
	fileServer := http.StripPrefix("/static/", http.FileServer(http.FS(sub)))
	mux.Handle("GET /static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		fileServer.ServeHTTP(w, r)
	}))
}

func (s *server) routePages(mux *http.ServeMux, protect func(http.Handler) http.Handler) {
	mux.Handle("GET /{$}", protect(s.page("home", "Dashboard", nil)))
	mux.Handle("GET /network", protect(s.page("network", "Network", nil)))
	mux.Handle("GET /clients", protect(s.page("clients", "Clients", nil)))
	mux.Handle("GET /client_stats/{id}", protect(http.HandlerFunc(s.clientStats)))
	mux.Handle("GET /system", protect(s.page("system", "System", nil)))
	mux.Handle("GET /logs", protect(s.page("logs", "Logs", nil)))
	mux.Handle("GET /settings", protect(s.page("settings", "Settings", func(d *pageData) {
		set := s.st.Settings()
		d.WAN = strings.Join(set.WANInterfaces, ", ")
		d.Wireless = strings.Join(set.WirelessInterfaces, ", ")
	})))
}
