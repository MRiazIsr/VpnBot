package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// Вход в админку не ограничивал число попыток: пароль можно было подбирать
// без пауз.
func TestLogin_LocksOutAddressAfterRepeatedFailures(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "correct-horse-battery")
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/login", Login([]byte("0123456789abcdef0123456789abcdef")))

	post := func(ip, password string) int {
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(`{"password":"`+password+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = ip + ":40000"
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}

	for i := 1; i <= 5; i++ {
		if code := post("203.0.113.5", "wrong"); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d with a wrong password: got %d, want 401", i, code)
		}
	}
	if code := post("203.0.113.5", "correct-horse-battery"); code != http.StatusTooManyRequests {
		t.Fatalf("after 5 failures the address must be locked out even with the right password: got %d, want 429", code)
	}
	if code := post("203.0.113.9", "correct-horse-battery"); code != http.StatusOK {
		t.Fatalf("another address must not be affected: got %d, want 200", code)
	}
}

func TestLoginLimiter_UnlocksAfterWindow(t *testing.T) {
	l := newLoginLimiter()
	start := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		l.fail("203.0.113.5", start)
	}
	if !l.blocked("203.0.113.5", start.Add(14*time.Minute)) {
		t.Fatal("address must stay locked for 15 minutes after the first failure")
	}
	if l.blocked("203.0.113.5", start.Add(16*time.Minute)) {
		t.Fatal("address must be unlocked once the window has passed")
	}
}

func TestLoginLimiter_FourFailuresDoNotLock(t *testing.T) {
	l := newLoginLimiter()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 4; i++ {
		l.fail("203.0.113.5", now)
	}
	if l.blocked("203.0.113.5", now) {
		t.Fatal("a few typos must not lock the admin out")
	}
}
