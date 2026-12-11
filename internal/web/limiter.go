package web

import (
	"sync"
	"time"
)

const (
	maxLoginFailures  = 5
	loginWindow       = 15 * time.Minute
	loginFailDelay    = 300 * time.Millisecond
	maxLimiterEntries = 1024
)

type failure struct {
	count int
	first time.Time
}

// limiter throttles failed logins per client IP.
type limiter struct {
	mu    sync.Mutex
	m     map[string]*failure
	now   func() time.Time
	delay time.Duration // pause after each failed attempt
}

func newLimiter(now func() time.Time, delay time.Duration) *limiter {
	if now == nil {
		now = time.Now
	}
	return &limiter{m: map[string]*failure{}, now: now, delay: delay}
}

// blocked reports whether ip has used up its failures in the current window.
func (l *limiter) blocked(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, ok := l.m[ip]
	if !ok {
		return false
	}
	if l.now().Sub(f.first) >= loginWindow {
		delete(l.m, ip)
		return false
	}
	return f.count >= maxLoginFailures
}

// fail records a failed attempt and pauses to slow down guessing.
func (l *limiter) fail(ip string) {
	l.mu.Lock()
	now := l.now()
	f, ok := l.m[ip]
	if ok && now.Sub(f.first) >= loginWindow {
		ok = false
	}
	if !ok {
		if len(l.m) >= maxLimiterEntries {
			for k, v := range l.m {
				if now.Sub(v.first) >= loginWindow {
					delete(l.m, k)
				}
			}
			if len(l.m) >= maxLimiterEntries {
				clear(l.m)
			}
		}
		f = &failure{first: now}
		l.m[ip] = f
	}
	f.count++
	l.mu.Unlock()
	if l.delay > 0 {
		time.Sleep(l.delay)
	}
}

func (l *limiter) reset(ip string) {
	l.mu.Lock()
	delete(l.m, ip)
	l.mu.Unlock()
}

func (l *limiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.m)
}
