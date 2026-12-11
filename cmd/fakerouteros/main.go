// Command fakerouteros serves a fake RouterOS REST API for local development.
package main

import (
	"flag"
	"log"
	"net/http"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros/fake"
)

func main() {
	listen := flag.String("listen", ":18080", "listen address")
	user := flag.String("user", "admin", "basic auth user")
	pass := flag.String("pass", "admin", "basic auth password")
	flag.Parse()

	r := fake.New()
	r.User, r.Password = *user, *pass
	go func() {
		for range time.Tick(time.Second) {
			r.Advance()
		}
	}()
	srv := &http.Server{Addr: *listen, Handler: r, ReadHeaderTimeout: 5 * time.Second}
	log.Printf("fake RouterOS listening on %s", *listen)
	log.Fatal(srv.ListenAndServe())
}
