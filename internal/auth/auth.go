// Package auth implements in-memory cookie sessions with env credentials.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"strings"
	"sync"
	"time"
)

// CookieName is the session cookie name.
const CookieName = "session"

// Manager holds the credentials and active sessions.
type Manager struct {
	user, pass [32]byte
	ttl        time.Duration
	now        func() time.Time
	secure     bool

	mu       sync.Mutex
	sessions map[string]time.Time
}

// New creates a Manager. now may be nil.
func New(user, password string, ttl time.Duration, now func() time.Time) *Manager {
	if now == nil {
		now = time.Now
	}
	return &Manager{
		user:     sha256.Sum256([]byte(user)),
		pass:     sha256.Sum256([]byte(password)),
		ttl:      ttl,
		now:      now,
		sessions: map[string]time.Time{},
	}
}

// SetSecureCookies marks session cookies Secure (HTTPS only). Call before serving.
func (m *Manager) SetSecureCookies(on bool) { m.secure = on }

// Check compares credentials in constant time.
func (m *Manager) Check(user, password string) bool {
	u := sha256.Sum256([]byte(user))
	p := sha256.Sum256([]byte(password))
	a := subtle.ConstantTimeCompare(u[:], m.user[:])
	b := subtle.ConstantTimeCompare(p[:], m.pass[:])
	return a&b == 1
}

// Create starts a session and sets the cookie.
func (m *Manager) Create(w http.ResponseWriter) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		panic("auth: crypto/rand failed: " + err.Error())
	}
	tok := base64.RawURLEncoding.EncodeToString(buf)
	m.mu.Lock()
	m.purgeLocked()
	m.sessions[tok] = m.now().Add(m.ttl)
	m.mu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: tok, Path: "/", MaxAge: int(m.ttl.Seconds()),
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: m.secure,
	})
}

// Purge drops expired sessions, including ones never presented again.
func (m *Manager) Purge() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeLocked()
}

func (m *Manager) purgeLocked() {
	now := m.now()
	for k, exp := range m.sessions {
		if !now.Before(exp) {
			delete(m.sessions, k)
		}
	}
}

// Valid reports whether the request carries a live session.
func (m *Manager) Valid(r *http.Request) bool {
	c, err := r.Cookie(CookieName)
	if err != nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	exp, ok := m.sessions[c.Value]
	if !ok {
		return false
	}
	if !m.now().Before(exp) {
		delete(m.sessions, c.Value)
		return false
	}
	return true
}

// Destroy ends the session and clears the cookie.
func (m *Manager) Destroy(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(CookieName); err == nil {
		m.mu.Lock()
		delete(m.sessions, c.Value)
		m.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: m.secure,
	})
}

// Middleware requires a valid session: 401 JSON for /api/*, else redirect.
func (m *Manager) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m.Valid(r) {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte("{\"error\":\"unauthorized\"}\n"))
			return
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})
}
