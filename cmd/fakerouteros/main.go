// Command fakerouteros serves a fake RouterOS REST API for local development.
package main

import (
	"flag"
	"log"
	"net/http"
	"time"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros/fake"
)

// wanEth1Routes are the seeded default routes via wan_eth1.
var wanEth1Routes = []string{"*8000001E", "*8000001F"}

func main() {
	listen := flag.String("listen", ":18080", "listen address")
	user := flag.String("user", "admin", "basic auth user")
	pass := flag.String("pass", "admin", "basic auth password")
	gwDown := flag.Duration("gateway-down-after", 0, "mark wan_eth1 routes inactive (gateway unreachable) after this delay; 0 = off")
	gwUp := flag.Duration("gateway-up-after", 0, "restore wan_eth1 routes after this delay from start; 0 = never")
	logLines := flag.Int("log-lines", 0, "fill the system log with this many lines (max 1000, a full buffer); 0 = 30 seeded lines")
	flag.Parse()

	r := fake.New()
	r.User, r.Password = *user, *pass
	if *logLines > 0 {
		r.FillLog(*logLines)
	}
	go func() {
		for range time.Tick(time.Second) {
			r.Advance()
		}
	}()
	setGateway := func(after time.Duration, inactive bool) {
		if after <= 0 {
			return
		}
		time.AfterFunc(after, func() {
			for _, id := range wanEth1Routes {
				r.SetRouteInactive(id, inactive)
			}
			log.Printf("wan_eth1 gateway inactive=%v", inactive)
		})
	}
	setGateway(*gwDown, true)
	setGateway(*gwUp, false)
	srv := &http.Server{Addr: *listen, Handler: r, ReadHeaderTimeout: 5 * time.Second}
	log.Printf("fake RouterOS listening on %s", *listen)
	log.Fatal(srv.ListenAndServe())
}
