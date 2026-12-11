package web

import "net/http"

type pages struct{}

func loadPages() *pages { return &pages{} }

func (s *server) routePublic(mux *http.ServeMux) {
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		if !s.auth.Check(r.FormValue("username"), r.FormValue("password")) {
			http.Error(w, "invalid credentials", http.StatusUnauthorized)
			return
		}
		s.auth.Create(w)
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
}

func (s *server) routePages(mux *http.ServeMux, protect func(http.Handler) http.Handler) {}
