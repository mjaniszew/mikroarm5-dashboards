package auth

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newMgr() (*Manager, *clock) {
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	return New("admin", "s3cret", 24*time.Hour, c.now), c
}

func TestCheck(t *testing.T) {
	m, _ := newMgr()
	if !m.Check("admin", "s3cret") {
		t.Fatal("valid creds rejected")
	}
	for _, c := range [][2]string{{"admin", "x"}, {"x", "s3cret"}, {"", ""}, {"admin", "s3cret2"}} {
		if m.Check(c[0], c[1]) {
			t.Fatalf("accepted %v", c)
		}
	}
}

func TestCreateCookieAttrs(t *testing.T) {
	m, _ := newMgr()
	w := httptest.NewRecorder()
	m.Create(w)
	cs := w.Result().Cookies()
	if len(cs) != 1 {
		t.Fatalf("cookies=%d", len(cs))
	}
	c := cs[0]
	if c.Name != "session" || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.MaxAge != 86400 {
		t.Fatalf("bad cookie %+v", c)
	}
	b, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil || len(b) != 32 {
		t.Fatalf("token not 32 bytes base64url: %v %d", err, len(b))
	}
	w2 := httptest.NewRecorder()
	m.Create(w2)
	if w2.Result().Cookies()[0].Value == c.Value {
		t.Fatal("tokens not unique")
	}
}

func login(m *Manager) *http.Cookie {
	w := httptest.NewRecorder()
	m.Create(w)
	return w.Result().Cookies()[0]
}

func TestMiddleware(t *testing.T) {
	m, _ := newMgr()
	h := m.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("hi")) }))

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/network", nil))
	if w.Code != 303 || w.Header().Get("Location") != "/login" {
		t.Fatalf("page: %d %s", w.Code, w.Header().Get("Location"))
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/dashboard", nil))
	if w.Code != 401 || w.Body.String() != "{\"error\":\"unauthorized\"}\n" || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("api: %d %q", w.Code, w.Body.String())
	}
	c := login(m)
	r := httptest.NewRequest("GET", "/api/dashboard", nil)
	r.AddCookie(c)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("authed: %d", w.Code)
	}
}

func TestDestroy(t *testing.T) {
	m, _ := newMgr()
	c := login(m)
	r := httptest.NewRequest("POST", "/logout", nil)
	r.AddCookie(c)
	w := httptest.NewRecorder()
	m.Destroy(w, r)
	cc := w.Result().Cookies()
	if len(cc) != 1 || cc[0].MaxAge >= 0 {
		t.Fatalf("cookie not cleared: %+v", cc)
	}
	if m.Valid(r) {
		t.Fatal("session still valid")
	}
}

func TestExpiry(t *testing.T) {
	m, clk := newMgr()
	c := login(m)
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(c)
	clk.t = clk.t.Add(24*time.Hour - time.Second)
	if !m.Valid(r) {
		t.Fatal("should be valid")
	}
	clk.t = clk.t.Add(2 * time.Second)
	if m.Valid(r) {
		t.Fatal("should be expired")
	}
	m.mu.Lock()
	n := len(m.sessions)
	m.mu.Unlock()
	if n != 0 {
		t.Fatalf("expired session not purged: %d", n)
	}
}

func TestSecureCookieFlag(t *testing.T) {
	m, _ := newMgr()
	if c := login(m); c.Secure {
		t.Fatal("Secure set by default (plain HTTP)")
	}
	m.SetSecureCookies(true)
	c := login(m)
	if !c.Secure {
		t.Fatal("login cookie not Secure over HTTPS")
	}
	r := httptest.NewRequest("POST", "/logout", nil)
	r.AddCookie(c)
	w := httptest.NewRecorder()
	m.Destroy(w, r)
	if cc := w.Result().Cookies(); len(cc) != 1 || !cc[0].Secure || cc[0].MaxAge >= 0 {
		t.Fatalf("logout cookie %+v", cc)
	}
}

func TestPurgeRemovesExpiredSessions(t *testing.T) {
	m, clk := newMgr()
	for range 3 {
		login(m)
	}
	clk.t = clk.t.Add(12 * time.Hour)
	valid := login(m) // expires 12h after the first three
	clk.t = clk.t.Add(12 * time.Hour)
	m.Purge() // the first three expired and were never presented again
	m.mu.Lock()
	n := len(m.sessions)
	m.mu.Unlock()
	if n != 1 {
		t.Fatalf("sessions after purge = %d; want 1", n)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(valid)
	if !m.Valid(r) {
		t.Fatal("unexpired session should survive purge")
	}
}
