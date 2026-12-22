package handlers

import (
	"sync"
	"time"
)

const (
	loginMaxFailures = 5
	loginWindow      = 15 * time.Minute
)

// loginLimiter закрывает вход с адреса после loginMaxFailures неудач подряд в
// пределах loginWindow. Просроченные записи убираются при каждой новой
// неудаче, поэтому память не растёт от перебора с разных адресов.
type loginLimiter struct {
	mu      sync.Mutex
	entries map[string]loginEntry
}

type loginEntry struct {
	failures int
	resetAt  time.Time
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{entries: map[string]loginEntry{}}
}

func (l *loginLimiter) fail(ip string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, e := range l.entries {
		if !now.Before(e.resetAt) {
			delete(l.entries, k)
		}
	}
	e, ok := l.entries[ip]
	if !ok {
		e.resetAt = now.Add(loginWindow)
	}
	e.failures++
	l.entries[ip] = e
}

func (l *loginLimiter) blocked(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[ip]
	return ok && now.Before(e.resetAt) && e.failures >= loginMaxFailures
}
