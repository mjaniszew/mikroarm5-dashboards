package routeros_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros"
	"github.com/mjaniszew/mikroarm5-dashboards/internal/routeros/fake"
)

func TestFakeRouter(t *testing.T) {
	f := fake.New()
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := routeros.New(srv.URL+"/rest", "admin", "admin", false)
	ctx := context.Background()

	before, err := c.Interfaces(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.AddTraffic("wan_eth1", 10, 20)
	f.Advance()
	after, _ := c.Interfaces(ctx)
	for i := range before {
		if before[i].Name == "wan_eth1" && after[i].RxBytes < before[i].RxBytes+10 {
			t.Errorf("counters did not grow: %v -> %v", before[i], after[i])
		}
	}
	if h, err := c.Health(ctx); err != nil || h.TemperatureC == nil {
		t.Errorf("health %v %v", h, err)
	}
	f.SetHealthTemp(nil)
	if h, _ := c.Health(ctx); h.TemperatureC != nil {
		t.Error("expected nil temp")
	}
	f.FailNext(http.StatusInternalServerError)
	if _, err := c.Identity(ctx); err == nil {
		t.Error("expected injected failure")
	}
	if n, err := c.Identity(ctx); err != nil || n != "hEXer" {
		t.Errorf("identity %q %v", n, err)
	}
	bad := routeros.New(srv.URL+"/rest", "admin", "nope", false)
	if _, err := bad.Resource(ctx); !errors.Is(err, routeros.ErrUnauthorized) {
		t.Errorf("err %v", err)
	}
}
